// Command piegen-load prepares and checks the load test in loadtest/.
//
//	piegen-load prep   -db URL -gateway URL -out loadtest/run
//	k6 run loadtest/pay.js
//	piegen-load report -db URL -redis URL -metrics URL -plan loadtest/run/plan.json -k6 loadtest/run/k6.json
//
// prep registers a load-test user and its agents, signs their mandates, and
// writes every payment request k6 will send, already signed, so k6 needs no
// Ed25519. A signature carries a timestamp the gateway accepts for five
// minutes either way; prep signs with a time two minutes ahead, so the
// requests are good from three minutes before prep ran until seven after.
//
// There are two groups of agents:
//
//   - steady: each has one mandate with room to spare; k6 sends their
//     payments at a constant rate. Amounts are small and never repeat for an
//     agent, and an agent's ten minutes of payments stay under its approval
//     threshold, so the policy's split and repeat rules don't turn the run
//     into a queue of approvals. This measures the full path: policy, budget,
//     risk, the rail, settlement.
//   - burst: each has one small mandate, and k6 sends all of its payments at
//     the same moment, asking for about twice the cap. This is the overspend
//     test.
//
// report waits for every payment to settle, then checks each mandate: the
// money settled never exceeds the cap, the budget in Redis agrees with
// Postgres to the paisa, and spent + held never exceeds the cap. It writes
// loadtest/results.md, loadtest/results.json and the README section, and
// exits 1 if any mandate was overspent or too many requests failed.
package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/shivemn/piegen/gateway/internal/api"
	"github.com/shivemn/piegen/gateway/internal/auth"
	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/mandates"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: piegen-load prep|report [flags]")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "prep":
		err = prepCmd(os.Args[2:])
	case "report":
		var failed bool
		failed, err = reportCmd(os.Args[2:])
		if err == nil && failed {
			os.Exit(1)
		}
	default:
		err = fmt.Errorf("unknown command %q: want prep or report", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "piegen-load:", err)
		os.Exit(2)
	}
}

// Plan is what prep did, for k6 and report.
type Plan struct {
	Run      string        `json:"run"`
	UserID   string        `json:"user_id"`
	SignedAt time.Time     `json:"signed_at"` // the timestamp in every signature
	Rate     int           `json:"rate"`      // steady requests a second
	Duration int           `json:"duration_s"`
	Mandates []PlanMandate `json:"mandates"`
}

// PlanMandate is one mandate and how many payments k6 will ask for under it.
type PlanMandate struct {
	ID       string `json:"id"`
	AgentID  string `json:"agent_id"`
	Group    string `json:"group"` // steady or burst
	CapPaise int64  `json:"cap_paise"`
	Requests int    `json:"requests"`
	AskPaise int64  `json:"ask_paise"` // the sum of every payment asked for
}

// Request is one signed request, as k6 sends it.
type Request struct {
	Path    string            `json:"path"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

var payees = []string{"grocer@okaxis", "dairy@ybl"}

func prepCmd(args []string) error {
	fs := flag.NewFlagSet("prep", flag.ExitOnError)
	dbURL := fs.String("db", os.Getenv("PIEGEN_DATABASE_URL"), "Postgres URL")
	gateway := fs.String("gateway", "http://127.0.0.1:8080", "gateway URL")
	out := fs.String("out", "loadtest/run", "folder for plan.json, steady.json and burst.json")
	steadyAgents := fs.Int("agents", 100, "steady agents")
	rate := fs.Int("rate", 500, "steady requests a second")
	duration := fs.Int("duration", 60, "seconds of steady load")
	burstAgents := fs.Int("burst-agents", 100, "burst agents")
	burstSize := fs.Int("burst-size", 20, "payments each burst agent sends at once")
	_ = fs.Parse(args)

	total := *rate * *duration
	perAgent := (total + *steadyAgents - 1) / *steadyAgents
	if perAgent > 400 {
		return fmt.Errorf("%d payments per steady agent: amounts would repeat; add agents or lower the rate", perAgent)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	db, err := sql.Open("pgx", *dbURL)
	if err != nil {
		return err
	}
	defer db.Close()

	run := strconv.FormatInt(time.Now().Unix()%1_000_000_000, 36)
	user := keyPair()
	userID := "usr_load_" + run
	if _, err := db.ExecContext(ctx, `INSERT INTO users (id, name, public_key) VALUES ($1, 'Load test', $2)`,
		userID, []byte(user.Public().(ed25519.PublicKey))); err != nil {
		return fmt.Errorf("register user: %w", err)
	}
	gw := &client{base: strings.TrimRight(*gateway, "/"), id: userID, key: user}
	plan := Plan{Run: run, UserID: userID, Rate: *rate, Duration: *duration}
	// Sign two minutes ahead: see the package comment.
	plan.SignedAt = time.Now().Add(2 * time.Minute).Truncate(time.Second)

	type agent struct {
		id, mandate string
		key         ed25519.PrivateKey
	}
	newAgent := func(group string, n int, capPaise, perTxn, threshold int64) (agent, error) {
		a := agent{id: fmt.Sprintf("agt_load_%s_%s%03d", run, group[:1], n), key: keyPair()}
		if _, err := db.ExecContext(ctx, `INSERT INTO agents (id, user_id, name, public_key) VALUES ($1, $2, $3, $4)`,
			a.id, userID, "Load "+group+" "+strconv.Itoa(n), []byte(a.key.Public().(ed25519.PublicKey))); err != nil {
			return a, fmt.Errorf("register agent: %w", err)
		}
		a.mandate = fmt.Sprintf("man_load_%s_%s%03d", run, group[:1], n)
		return a, createMandate(ctx, gw, userID, a.id, a.mandate, capPaise, perTxn, threshold)
	}

	// Steady: amounts of 50, 51, 52... paise, so an agent never repeats one,
	// and even 400 of them add up to ₹998: under the ₹1,000 approval
	// threshold, so the split rule never fires. 30,000 payments come to
	// about ₹60,000, within the simulator payer's ₹1,00,000.
	const steadyCap, steadyPerTxn, steadyThreshold = 5_000_00, 1_000_00, 1_000_00
	steady := make([]Request, 0, total)
	agents := make([]agent, *steadyAgents)
	for i := range agents {
		if agents[i], err = newAgent("steady", i, steadyCap, steadyPerTxn, steadyThreshold); err != nil {
			return err
		}
		plan.Mandates = append(plan.Mandates, PlanMandate{ID: agents[i].mandate, AgentID: agents[i].id, Group: "steady", CapPaise: steadyCap})
	}
	for k := range total {
		i, j := k%*steadyAgents, k / *steadyAgents
		amount := int64(50 + j%400)
		r, err := signedPayment(agents[i].id, agents[i].key, agents[i].mandate, payees[k%2], amount, fmt.Sprintf("s%d", j), plan.SignedAt)
		if err != nil {
			return err
		}
		steady = append(steady, r)
		plan.Mandates[i].Requests++
		plan.Mandates[i].AskPaise += amount
	}

	// Burst: a ₹100 cap, and twenty payments of ₹9 to ₹12.80 at once.
	const burstCap = 100_00
	burst := make([][]Request, *burstAgents)
	for i := range burst {
		a, err := newAgent("burst", i, burstCap, burstCap, burstCap)
		if err != nil {
			return err
		}
		pm := PlanMandate{ID: a.mandate, AgentID: a.id, Group: "burst", CapPaise: burstCap}
		for j := range *burstSize {
			amount := int64(900 + 20*j)
			r, err := signedPayment(a.id, a.key, a.mandate, payees[j%2], amount, fmt.Sprintf("b%d", j), plan.SignedAt)
			if err != nil {
				return err
			}
			burst[i] = append(burst[i], r)
			pm.Requests++
			pm.AskPaise += amount
		}
		plan.Mandates = append(plan.Mandates, pm)
	}

	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	for name, v := range map[string]any{"plan.json": plan, "steady.json": steady, "burst.json": burst} {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(*out, name), b, 0o644); err != nil {
			return err
		}
	}
	fmt.Printf("run %s: %d steady agents (%d requests, %d/s for %ds), %d burst agents (%d at once each)\n",
		run, *steadyAgents, total, *rate, *duration, *burstAgents, *burstSize)
	fmt.Printf("signatures are good until %s; start k6 now\n", plan.SignedAt.Add(5*time.Minute).Local().Format("15:04:05"))
	return nil
}

func keyPair() ed25519.PrivateKey {
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	return k
}

func nonce() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func signedPayment(agentID string, key ed25519.PrivateKey, mandate, payee string, amount int64, ref string, at time.Time) (Request, error) {
	body, err := json.Marshal(map[string]any{
		"mandate_id": mandate, "payee_vpa": payee, "amount_paise": amount,
		"purpose": "load test", "idempotency_key": "load-" + ref,
	})
	if err != nil {
		return Request{}, err
	}
	req, _ := http.NewRequest(http.MethodPost, "http://gateway/v1/intents", bytes.NewReader(body))
	if err := auth.SignRequest(req, agentID, key, at, nonce()); err != nil {
		return Request{}, err
	}
	h := map[string]string{"Content-Type": "application/json"}
	for _, name := range auth.SignatureHeaders {
		h[name] = req.Header.Get(name)
	}
	return Request{Path: "/v1/intents", Headers: h, Body: string(body)}, nil
}

func createMandate(ctx context.Context, gw *client, userID, agentID, id string, capPaise, perTxn, threshold int64) error {
	now := time.Now()
	m := domain.Mandate{
		ID: id, Version: 1, AgentID: agentID, Purpose: "load test",
		TotalCap: domain.Money(capPaise), PerTxnCap: domain.Money(perTxn), ApprovalThreshold: domain.Money(threshold),
		AllowedPayees: payees, AllowedCategories: []string{}, ValidFrom: now.Add(-time.Minute).Truncate(time.Second).UTC(),
		ValidUntil: now.Add(24 * time.Hour).Truncate(time.Second).UTC(),
	}
	sig := ed25519.Sign(gw.key, mandates.SigningBytes(userID, m))
	body := api.MandateJSON{
		ID: m.ID, Version: m.Version, AgentID: m.AgentID, Purpose: m.Purpose,
		TotalCapPaise: capPaise, PerTxnCapPaise: perTxn, ApprovalThresholdPaise: threshold,
		AllowedPayees: m.AllowedPayees, AllowedCategories: m.AllowedCategories, ValidFrom: m.ValidFrom, ValidUntil: m.ValidUntil,
		Signature: base64.StdEncoding.EncodeToString(sig),
	}
	code, err := gw.do(ctx, http.MethodPost, "/v1/mandates", body, nil)
	if err != nil {
		return err
	}
	if code != http.StatusCreated && code != http.StatusOK {
		return fmt.Errorf("mandate %s: HTTP %d", id, code)
	}
	return nil
}

type client struct {
	base string
	id   string
	key  ed25519.PrivateKey
}

func (c *client) do(ctx context.Context, method, path string, in, out any) (int, error) {
	var body []byte
	if in != nil {
		body, _ = json.Marshal(in)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if err := auth.SignRequest(req, c.id, c.key, time.Now(), nonce()); err != nil {
		return 0, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("gateway at %s: %w", c.base, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return resp.StatusCode, fmt.Errorf("%s %s: HTTP %d: %s", method, path, resp.StatusCode, bytes.TrimSpace(raw))
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp.StatusCode, err
		}
	}
	return resp.StatusCode, nil
}
