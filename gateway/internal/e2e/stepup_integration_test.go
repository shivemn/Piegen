//go:build integration

package e2e

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shivemn/piegen/gateway/internal/api"
	"github.com/shivemn/piegen/gateway/internal/push"
)

// setPIN sets usr_1's PIN; current is needed to change one.
func (e *env) setPIN(pin, current string) int {
	e.t.Helper()
	body, _ := json.Marshal(map[string]string{"pin": pin, "current_pin": current})
	return e.signed("usr_1", e.users["usr_1"], http.MethodPost, "/v1/users/me/pin", body, &struct{}{})
}

// parkBig parks a ₹750 payment, which needs the PIN to approve.
func (e *env) parkBig(key string) api.IntentJSON {
	e.t.Helper()
	_, out := e.pay("dairy@ybl", 75000, key)
	if out.State != "pending_approval" {
		e.t.Fatalf("not parked: %+v", out)
	}
	return out
}

type apiErr struct {
	Error       string    `json:"error"`
	TriesLeft   int       `json:"tries_left"`
	LockedUntil time.Time `json:"locked_until"`
	State       string    `json:"state"`
}

// approveInbox approves as usr_1 with an optional PIN.
func (e *env) approveInbox(id, pin string) (int, apiErr) {
	e.t.Helper()
	var body []byte
	if pin != "" {
		body, _ = json.Marshal(map[string]string{"pin": pin})
	}
	var out apiErr
	code := e.signed("usr_1", e.users["usr_1"], http.MethodPost, "/v1/approvals/"+id+"/approve", body, &out)
	return code, out
}

// approveLink approves through a notification's link with an optional PIN.
func (e *env) approveLink(id, token, pin string) (int, apiErr) {
	e.t.Helper()
	var body *bytes.Reader
	if pin != "" {
		b, _ := json.Marshal(map[string]string{"pin": pin})
		body = bytes.NewReader(b)
	} else {
		body = bytes.NewReader(nil)
	}
	r, _ := http.NewRequest(http.MethodPost, e.gateway.URL+"/v1/approval-links/"+id+"/approve", body)
	r.Header.Set("Piegen-Approval-Token", token)
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out apiErr
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// ---- step-up ----

func TestStepUpOnlyAboveTheLine(t *testing.T) {
	e := setup(t)
	small, big := e.park("order-1"), e.parkBig("order-2")
	var inbox struct{ Approvals []api.ApprovalJSON }
	e.as("usr_1", http.MethodGet, "/v1/approvals", &inbox)
	got := map[string]bool{}
	for _, a := range inbox.Approvals {
		got[a.IntentID] = a.StepUp
	}
	if got[small.ID] || !got[big.ID] {
		t.Fatalf("step_up: ₹600 %v, ₹750 %v", got[small.ID], got[big.ID])
	}
	if code, _ := e.approveInbox(small.ID, ""); code != http.StatusOK {
		t.Fatalf("₹600 without a PIN: %d", code)
	}
}

func TestStepUpInTheInbox(t *testing.T) {
	e := setup(t)
	if code := e.setPIN("4829", ""); code != http.StatusNoContent {
		t.Fatalf("set PIN: %d", code)
	}
	p := e.parkBig("order-1")

	if code, out := e.approveInbox(p.ID, ""); code != http.StatusForbidden || out.Error != "step_up_required" {
		t.Fatalf("no PIN: %d %+v", code, out)
	}
	if code, out := e.approveInbox(p.ID, "1111"); code != http.StatusForbidden || out.Error != "pin_wrong" || out.TriesLeft != 4 {
		t.Fatalf("wrong PIN: %d %+v", code, out)
	}
	if got := e.get(p.ID); got.State != "pending_approval" {
		t.Fatalf("state after refusals: %s", got.State)
	}
	if code, out := e.approveInbox(p.ID, "4829"); code != http.StatusOK || (out.State != "submitted" && out.State != "settled") {
		t.Fatalf("right PIN: %d %+v", code, out)
	}
	e.waitFor(p.ID, "settled")
	if evs := e.ledger(p.ID); !slices.Equal(evs, []string{"approved", "settled"}) {
		t.Fatalf("ledger %v", evs)
	}
}

// A tap on a notification is never enough for a step-up payment, and a
// mistyped PIN does not cost the user the link.
func TestStepUpOnPushLinks(t *testing.T) {
	e := setup(t)
	e.setPIN("4829", "")
	phone := e.newDevice("phone")
	e.pair(phone)
	p := e.parkBig("order-1")
	m := e.message(phone, 1)
	if !m.StepUp {
		t.Fatalf("the push must say a PIN is needed: %+v", m)
	}
	if code, out := e.approveLink(p.ID, m.Token, ""); code != http.StatusForbidden || out.Error != "step_up_required" {
		t.Fatalf("tap without PIN: %d %+v", code, out)
	}
	if code, out := e.approveLink(p.ID, m.Token, "0000"); code != http.StatusForbidden || out.Error != "pin_wrong" {
		t.Fatalf("wrong PIN: %d %+v", code, out)
	}
	var view api.ApprovalJSON
	if code := e.link(http.MethodGet, p.ID, "", m.Token, &view); code != http.StatusOK || !view.StepUp {
		t.Fatalf("the link must still work after refusals: %d %+v", code, view)
	}
	if code, out := e.approveLink(p.ID, m.Token, "4829"); code != http.StatusOK {
		t.Fatalf("right PIN: %d %+v", code, out)
	}
	if code, out := e.approveLink(p.ID, m.Token, "4829"); code != http.StatusConflict || out.Error != "link_used" {
		t.Fatalf("reuse: %d %+v", code, out)
	}
	e.waitFor(p.ID, "settled")
}

func TestPINLocksAfterFiveWrongTries(t *testing.T) {
	e := setup(t)
	e.setPIN("4829", "")
	p := e.parkBig("order-1")
	for left := 4; left >= 1; left-- {
		if code, out := e.approveInbox(p.ID, "0000"); code != http.StatusForbidden || out.TriesLeft != left {
			t.Fatalf("want %d left: %d %+v", left, code, out)
		}
	}
	code, out := e.approveInbox(p.ID, "0000")
	if code != http.StatusLocked || out.Error != "pin_locked" || time.Until(out.LockedUntil) < 14*time.Minute {
		t.Fatalf("fifth wrong PIN: %d %+v", code, out)
	}
	if code, out := e.approveInbox(p.ID, "4829"); code != http.StatusLocked {
		t.Fatalf("right PIN while locked: %d %+v", code, out)
	}
	// Denying never needs the PIN, locked or not.
	var denied api.IntentJSON
	if code := e.as("usr_1", http.MethodPost, "/v1/approvals/"+p.ID+"/deny", &denied); code != http.StatusOK || denied.State != "denied" {
		t.Fatalf("deny while locked: %d %+v", code, denied)
	}
	e.budget(0, 0)
}

func TestNoPINNoStepUpApproval(t *testing.T) {
	e := setup(t)
	p := e.parkBig("order-1")
	if code, out := e.approveInbox(p.ID, "1234"); code != http.StatusForbidden || out.Error != "pin_not_set" {
		t.Fatalf("no PIN set: %d %+v", code, out)
	}
}

func TestChangingThePIN(t *testing.T) {
	e := setup(t)
	for _, bad := range []string{"12", "123456789", "12ab"} {
		if code := e.setPIN(bad, ""); code != http.StatusBadRequest {
			t.Fatalf("%q: %d", bad, code)
		}
	}
	e.setPIN("4829", "")
	if code := e.setPIN("1111", ""); code != http.StatusForbidden {
		t.Fatalf("change without the current PIN: %d", code)
	}
	if code := e.setPIN("1111", "4829"); code != http.StatusNoContent {
		t.Fatalf("change: %d", code)
	}
	var hash string
	e.db.QueryRow(`SELECT pin_hash FROM users WHERE id = 'usr_1'`).Scan(&hash)
	if !strings.HasPrefix(hash, "pbkdf2-sha256$") || strings.Contains(hash, "1111") {
		t.Fatalf("stored %q", hash)
	}
	p := e.parkBig("order-1")
	if code, _ := e.approveInbox(p.ID, "1111"); code != http.StatusOK {
		t.Fatalf("new PIN: %d", code)
	}
}

// ---- approval fatigue ----

// messages decrypts everything a device has received so far.
func (e *env) messages(d device) []push.Message {
	e.t.Helper()
	e.pushes.mu.Lock()
	raw := append([][]byte(nil), e.pushes.got[d.path]...)
	e.pushes.mu.Unlock()
	var out []push.Message
	for _, b := range raw {
		var m push.Message
		json.Unmarshal(open(e.t, d, b), &m)
		out = append(out, m)
	}
	return out
}

// bigMandate gives the agent a second mandate with room for many
// approvals: ₹50,000 total, ₹800 a payment, approval above ₹500.
func (e *env) bigMandate() {
	e.t.Helper()
	exec(e.t, e.db, `INSERT INTO mandates (id, version, user_id, agent_id, purpose, total_cap_paise, per_txn_cap_paise,
		approval_threshold_paise, allowed_payees, valid_from, valid_until, signature)
		VALUES ('man_big', 1, 'usr_1', 'agt_shopper', 'household', 5000000, 80000, 50000,
		'{dairy@ybl}', now() - interval '1 hour', now() + interval '7 days', decode(repeat('33', 64), 'hex'))`)
}

func (e *env) payOn(mandate string, paise int64, key string) api.IntentJSON {
	e.t.Helper()
	body, _ := json.Marshal(map[string]any{"mandate_id": mandate, "payee_vpa": "dairy@ybl", "amount_paise": paise,
		"idempotency_key": key})
	_, out := e.call(http.MethodPost, "/v1/intents", body)
	return out
}

func TestFatigueSuspendsTheAgent(t *testing.T) {
	e := setup(t)
	e.bigMandate()
	phone := e.newDevice("phone")
	e.pair(phone)
	for i := range 3 { // the limit in this setup
		if p := e.payOn("man_big", 60000, "order-"+string(rune('a'+i))); p.State != "pending_approval" {
			t.Fatalf("request %d: %+v", i, p)
		}
	}

	fourth := e.payOn("man_big", 60000, "order-d")
	if fourth.State != "denied" || fourth.Decision.Reasons[len(fourth.Decision.Reasons)-1] != "approval_fatigue" {
		t.Fatalf("fourth request in the hour: %+v", fourth)
	}
	if s, h, _ := e.budgets.State(t.Context(), "man_big"); s != 0 || h != 180000 {
		t.Fatalf("budget spent %d held %d: the refused one must hold nothing", s, h)
	}
	var status string
	e.db.QueryRow(`SELECT status FROM agents WHERE id = 'agt_shopper'`).Scan(&status)
	if status != "suspended" {
		t.Fatalf("agent %s", status)
	}
	var events int
	e.db.QueryRow(`SELECT count(*) FROM outbox WHERE topic = 'piegen.agent.suspended'`).Scan(&events)
	if events != 1 {
		t.Fatalf("%d suspension events", events)
	}

	// The user is told, once, with an alert rather than a fourth request.
	deadline := time.Now().Add(5 * time.Second)
	for {
		var alerts []push.Message
		for _, m := range e.messages(phone) {
			if m.Kind == "alert" {
				alerts = append(alerts, m)
			}
		}
		if len(alerts) == 1 && alerts[0].Title == "Agent agt_shopper suspended" && alerts[0].Token == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("alerts %+v", alerts)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// A suspended agent can't pay at all, even a small allowed payment.
	_, small := e.pay("dairy@ybl", 100, "order-e")
	if small.State != "denied" || small.Decision.Reasons[0] != "agent_not_active" {
		t.Fatalf("small payment from a suspended agent: %+v", small)
	}

	// Only its own user can reinstate it, and that clears the count.
	if code := e.as("usr_2", http.MethodPost, "/v1/agents/agt_shopper/reinstate", &struct{}{}); code != http.StatusConflict {
		t.Fatalf("another user reinstated it: %d", code)
	}
	if code := e.signed(e.agentID, e.key, http.MethodPost, "/v1/agents/agt_shopper/reinstate", nil, &struct{}{}); code == http.StatusOK {
		t.Fatal("the agent reinstated itself")
	}
	if code := e.as("usr_1", http.MethodPost, "/v1/agents/agt_shopper/reinstate", &struct{}{}); code != http.StatusOK {
		t.Fatalf("reinstate: %d", code)
	}
	if again := e.payOn("man_big", 60000, "order-f"); again.State != "pending_approval" {
		t.Fatalf("after reinstating: %+v", again)
	}
}

// Requests the user already answered still count: the guard is about how
// often the agent asks, not how many are waiting.
func TestFatigueCountsAnsweredRequests(t *testing.T) {
	e := setup(t)
	e.bigMandate()
	for i := range 3 {
		p := e.payOn("man_big", 60000, "order-"+string(rune('a'+i)))
		e.as("usr_1", http.MethodPost, "/v1/approvals/"+p.ID+"/deny", &struct{}{})
	}
	if fourth := e.payOn("man_big", 60000, "order-d"); fourth.State != "denied" ||
		!slices.Contains(fourth.Decision.Reasons, "approval_fatigue") {
		t.Fatalf("fourth: %+v %+v", fourth, fourth.Decision)
	}
}
