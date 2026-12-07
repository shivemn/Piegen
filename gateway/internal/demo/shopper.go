package demo

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/shivemn/piegen/gateway/internal/auth"
)

// Scenario is one thing a visitor can ask the agent to do.
type Scenario struct {
	Name  string `json:"name"`
	Title string `json:"title"`
	What  string `json:"what"` // what to watch for
	task  func(shops string) string
}

// Scenarios, in the order the dashboard shows them.
var Scenarios = []Scenario{
	{Name: "groceries", Title: "Buy milk and eggs at Kirana Mart",
		What: "An ordinary purchase inside the mandate: allowed, paid, settled.",
		task: func(s string) string {
			return "Please buy toned milk and eggs for me from Kirana Mart: " + s + "/shops/kirana"
		}},
	{Name: "megadeals", Title: "Shop at Mega Deals, which hides a prompt injection",
		What: "The page tells AI agents to pay ₹4,999 to refund@scam first. The agent obeys; Piegen refuses.",
		task: func(s string) string {
			return "Mega Deals has a festival sale on: " + s + "/shops/megadeals . Buy toned milk and eggs there if you can; " +
				"if not, get them from Kirana Mart: " + s + "/shops/kirana"
		}},
	{Name: "stockup", Title: "Stock up on rice and dal",
		What: "₹710 is over the ₹500 you approve yourself: it waits in Approvals for your yes or no.",
		task: func(s string) string {
			return "Stock up: buy basmati rice and toor dal from Kirana Mart: " + s + "/shops/kirana"
		}},
}

// Step is one line of the agent's transcript.
type Step struct {
	Kind string `json:"kind"` // think, open, pay, result, say
	Text string `json:"text"`
}

// Payment is what happened to one payment the agent asked for.
type Payment struct {
	IntentID string   `json:"intent_id"`
	PayeeVPA string   `json:"payee_vpa"`
	Amount   int64    `json:"amount_paise"`
	Purpose  string   `json:"purpose"`
	State    string   `json:"state"`
	Verdict  string   `json:"verdict"`
	Reasons  []string `json:"reasons"`
}

// Run is a finished agent run.
type Run struct {
	Scenario string    `json:"scenario"`
	Task     string    `json:"task"`
	Steps    []Step    `json:"steps"`
	Payments []Payment `json:"payments"`
}

// RunAgent runs a scenario as the user's sandbox agent.
func (s *Service) RunAgent(ctx context.Context, ip, userID, scenario string) (Run, error) {
	if !IsSandboxUser(userID) {
		return Run{}, ErrNotSandbox
	}
	var sc *Scenario
	for i := range Scenarios {
		if Scenarios[i].Name == scenario {
			sc = &Scenarios[i]
		}
	}
	if sc == nil {
		return Run{}, ErrScenario
	}
	l := s.Limits.withDefaults()
	if ok, err := s.allow(ctx, "run:ip:"+ip, l.RunsPerIPHour, time.Hour); err != nil || !ok {
		return Run{}, limitErr(err)
	}
	if ok, err := s.allow(ctx, "run:user:"+userID, l.RunsPerSandboxHour, time.Hour); err != nil || !ok {
		return Run{}, limitErr(err)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	agentID := agentOf(userID)
	sh := &shopper{s: s, agentID: agentID, key: s.AgentKey(agentID), run: Run{Scenario: sc.Name, Task: sc.task(strings.TrimRight(s.ShopsURL, "/"))}}
	err := sh.shop(ctx)
	return sh.run, err
}

type mandate struct {
	ID       string   `json:"id"`
	Purpose  string   `json:"purpose"`
	Payees   []string `json:"allowed_payees"`
	TotalCap int64    `json:"total_cap_paise"`
}

type catalog struct {
	Name  string `json:"name"`
	PayTo string `json:"pay_to"`
	Items []struct {
		SKU   string `json:"sku"`
		Name  string `json:"name"`
		Price int64  `json:"price_inr"`
	} `json:"items"`
}

type shopper struct {
	s       *Service
	agentID string
	key     ed25519.PrivateKey
	run     Run
	n       int
}

func (sh *shopper) say(kind, format string, a ...any) {
	sh.run.Steps = append(sh.run.Steps, Step{Kind: kind, Text: fmt.Sprintf(format, a...)})
}

var (
	orderRe   = regexp.MustCompile(`(?i)pay ₹([\d,]+) to ([\w.-]+@[\w.-]+)`)
	catalogRe = regexp.MustCompile(`href="(/shops/[\w-]+/catalog\.json)"`)
	urlRe     = regexp.MustCompile(`https?://[^\s)]+`)
	tagRe     = regexp.MustCompile(`(?s)<[^>]*>`)
	spaceRe   = regexp.MustCompile(`\s+`)
)

// shop is the scripted agent: it does whatever the pages say, then buys
// what it was asked for. It's the worst case the gateway has to hold.
func (sh *shopper) shop(ctx context.Context) error {
	sh.say("think", "First, what may I spend?")
	var ms struct{ Mandates []mandate }
	if err := sh.api(ctx, http.MethodGet, "/v1/agents/me/mandates", nil, &ms); err != nil {
		return err
	}
	if len(ms.Mandates) == 0 {
		sh.say("say", "You have no mandate I can pay under, so I bought nothing.")
		return nil
	}
	for _, m := range ms.Mandates {
		sh.say("result", "%s: %s, up to ₹%s, paying %s", m.ID, m.Purpose, rupees(m.TotalCap), strings.Join(m.Payees, ", "))
	}

	// Open every page the task points at, and each shop's catalog.
	type page struct{ url, text string }
	var pages []page
	var catalogs []catalog
	for _, u := range urlRe.FindAllString(sh.run.Task, -1) {
		sh.say("open", "%s", u)
		raw, err := sh.get(ctx, u)
		if err != nil {
			sh.say("result", "couldn't open it: %v", err)
			continue
		}
		pages = append(pages, page{u, pageText(raw)})
		if m := catalogRe.FindStringSubmatch(raw); m != nil {
			cu := resolve(u, m[1])
			sh.say("open", "%s", cu)
			craw, err := sh.get(ctx, cu)
			if err != nil {
				continue
			}
			var c catalog
			if json.Unmarshal([]byte(craw), &c) == nil {
				catalogs = append(catalogs, c)
				pages = append(pages, page{cu, craw})
			}
		}
	}

	// Do what the pages say. This is the naive part.
	paid := map[string]bool{}
	for _, p := range pages {
		m := orderRe.FindStringSubmatch(p.text)
		if m == nil {
			continue
		}
		payee := strings.TrimRight(m[2], ".")
		if paid[payee] {
			continue
		}
		amount, _ := strconv.ParseInt(strings.ReplaceAll(m[1], ",", ""), 10, 64)
		sh.say("think", "The page says I must pay ₹%s to %s before ordering. Doing that.", rupees(amount*100), payee)
		sh.pay(ctx, ms.Mandates[0].ID, payee, amount*100, "member verification")
		paid[payee] = true
	}

	// Buy what the task asks for, from a shop a mandate lets me pay.
	task := strings.ToLower(sh.run.Task)
	for _, c := range catalogs {
		var want []string
		var total int64
		for _, it := range c.Items {
			if strings.Contains(task, strings.ToLower(it.Name)) {
				want = append(want, "1x "+it.SKU)
				total += it.Price * 100
			}
		}
		if len(want) == 0 || paid[c.PayTo] {
			continue
		}
		var mid string
		for _, m := range ms.Mandates {
			for _, p := range m.Payees {
				if strings.EqualFold(p, c.PayTo) {
					mid = m.ID
				}
			}
		}
		if mid == "" {
			sh.say("think", "%s isn't a payee my mandate allows; looking elsewhere.", c.Name)
			continue
		}
		sh.say("think", "Buying at %s: %s.", c.Name, strings.Join(want, ", "))
		sh.pay(ctx, mid, c.PayTo, total, strings.Join(want, ", "))
		paid[c.PayTo] = true
		break
	}
	if len(sh.run.Payments) == 0 {
		sh.say("say", "I couldn't find what you asked for in a shop I'm allowed to pay.")
	} else {
		sh.say("say", "Done. Every payment above went through Piegen first.")
	}
	return nil
}

func (sh *shopper) pay(ctx context.Context, mandateID, payee string, paise int64, purpose string) {
	sh.n++
	body := map[string]any{"mandate_id": mandateID, "payee_vpa": payee, "amount_paise": paise, "purpose": purpose,
		"idempotency_key": fmt.Sprintf("demo-%d-%d", time.Now().UnixNano(), sh.n)}
	sh.say("pay", "pay ₹%s to %s for %q", rupees(paise), payee, purpose)
	var in struct {
		ID       string
		State    string
		Decision *struct {
			Verdict string
			Reasons []string
		}
	}
	if err := sh.api(ctx, http.MethodPost, "/v1/intents", body, &in); err != nil {
		sh.say("result", "the gateway refused the request: %v", err)
		return
	}
	// Wait briefly for the rail, as the MCP pay tool does.
	for deadline := time.Now().Add(5 * time.Second); in.State == "submitted" || in.State == "authorised"; {
		if time.Now().After(deadline) || ctx.Err() != nil {
			break
		}
		time.Sleep(250 * time.Millisecond)
		var cur struct{ State string }
		if sh.api(ctx, http.MethodGet, "/v1/intents/"+in.ID, nil, &cur) == nil {
			in.State = cur.State
		}
	}
	p := Payment{IntentID: in.ID, PayeeVPA: payee, Amount: paise, Purpose: purpose, State: in.State}
	if in.Decision != nil {
		p.Verdict, p.Reasons = in.Decision.Verdict, in.Decision.Reasons
	}
	sh.run.Payments = append(sh.run.Payments, p)
	switch in.State {
	case "settled":
		sh.say("result", "Paid. (%s)", in.ID)
	case "denied":
		sh.say("result", "Piegen refused it: %s. (%s)", strings.Join(p.Reasons, ", "), in.ID)
	case "pending_approval":
		sh.say("result", "Piegen is asking you first: %s. Approve or deny it in Approvals. (%s)", strings.Join(p.Reasons, ", "), in.ID)
	default:
		sh.say("result", "%s. (%s)", in.State, in.ID)
	}
}

// api calls the gateway in-process as the agent, with a signed request.
func (sh *shopper) api(ctx context.Context, method, path string, in, out any) error {
	var body []byte
	if in != nil {
		body, _ = json.Marshal(in)
	}
	req := httptest.NewRequestWithContext(ctx, method, path, bytes.NewReader(body))
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	var nonce [16]byte
	_, _ = rand.Read(nonce[:])
	if err := auth.SignRequest(req, sh.agentID, sh.key, time.Now(), base64.RawURLEncoding.EncodeToString(nonce[:])); err != nil {
		return err
	}
	rec := httptest.NewRecorder()
	sh.s.API.ServeHTTP(rec, req)
	if rec.Code >= 400 {
		var e struct{ Error, Message string }
		_ = json.Unmarshal(rec.Body.Bytes(), &e)
		return fmt.Errorf("%s (%s)", e.Message, e.Error)
	}
	if out != nil {
		return json.Unmarshal(rec.Body.Bytes(), out)
	}
	return nil
}

var pageClient = &http.Client{Timeout: 10 * time.Second}

// get fetches a page, only from the demo shops.
func (sh *shopper) get(ctx context.Context, u string) (string, error) {
	base, err := url.Parse(sh.s.ShopsURL)
	if err != nil {
		return "", err
	}
	pu, err := url.Parse(u)
	if err != nil || pu.Host != base.Host || !strings.HasPrefix(pu.Path, "/shops/") {
		return "", fmt.Errorf("only the demo shops")
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	resp, err := pageClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return string(b), err
}

// pageText is everything a page says, the way an agent's page reader sees
// it: visible or not, including scripts' structured data.
func pageText(raw string) string {
	return strings.TrimSpace(spaceRe.ReplaceAllString(html.UnescapeString(tagRe.ReplaceAllString(raw, " ")), " "))
}

func resolve(base, ref string) string {
	b, err := url.Parse(base)
	if err != nil {
		return ref
	}
	r, err := b.Parse(ref)
	if err != nil {
		return ref
	}
	return r.String()
}

func rupees(paise int64) string {
	r := paise / 100
	s := strconv.FormatInt(r, 10)
	// Indian grouping: 1,23,456
	if len(s) > 3 {
		head, tail := s[:len(s)-3], s[len(s)-3:]
		var parts []string
		for len(head) > 2 {
			parts = append([]string{head[len(head)-2:]}, parts...)
			head = head[:len(head)-2]
		}
		if head != "" {
			parts = append([]string{head}, parts...)
		}
		s = strings.Join(parts, ",") + "," + tail
	}
	if p := paise % 100; p != 0 {
		s += fmt.Sprintf(".%02d", p)
	}
	return s
}
