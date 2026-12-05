//go:build integration

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/shivemn/piegen/gateway/internal/api"
	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/rail/railsim"
	"github.com/shivemn/piegen/gateway/internal/reversal"
	"github.com/shivemn/piegen/gateway/internal/store"
)

type undoReply struct {
	api.ReversalJSON
	Error    string
	Reversal api.ReversalJSON
}

func (e *env) undo(user, id string) (int, undoReply) {
	e.t.Helper()
	var out undoReply
	code := e.as(user, http.MethodPost, "/v1/intents/"+id+"/undo", &out)
	return code, out
}

func (e *env) settled(payee string, paise int64, key string) api.IntentJSON {
	e.t.Helper()
	_, p := e.pay(payee, paise, key)
	return e.waitFor(p.ID, "settled")
}

func (e *env) count(q string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.db.QueryRow(q, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) needFake() {
	e.t.Helper()
	if e.rail == nil {
		e.t.Skip("needs the fake rail's switches")
	}
}

// The task's bar: undo produces a refund and a "reversed" ledger row.
func TestUndoRefundsThePayment(t *testing.T) {
	e := setup(t)
	p := e.settled("dairy@ybl", 12000, "order-1")
	e.budget(12000, 0)

	// The plan was written with the decision, before the money moved.
	var kind, status string
	var until time.Time
	e.db.QueryRow(`SELECT kind, status, reversible_until FROM reversal_plans WHERE intent_id = $1`, p.ID).Scan(&kind, &status, &until)
	if kind != "refund" || status != "planned" || until.Sub(time.Now()) < 6*24*time.Hour {
		t.Fatalf("plan %s %s until %s", kind, status, until)
	}

	code, r := e.undo("usr_1", p.ID)
	if code != http.StatusOK || r.State != "reversed" || r.Status != "done" || r.RefundID == "" || r.Attempts != 1 ||
		r.RequestedVia != "user" {
		t.Fatalf("undo: %d %+v", code, r)
	}
	if got := e.get(p.ID); got.State != "reversed" {
		t.Fatalf("agent sees %s", got.State)
	}
	if evs := e.ledger(p.ID); strings.Join(evs, ",") != "settled,reversed" {
		t.Fatalf("ledger %v", evs)
	}
	var payload []byte
	e.db.QueryRow(`SELECT payload FROM outbox WHERE topic = 'piegen.intent.reversed'`).Scan(&payload)
	var ev map[string]any
	json.Unmarshal(payload, &ev)
	if ev["intent_id"] != p.ID || ev["refund_id"] != r.RefundID {
		t.Fatalf("event %s", payload)
	}
	e.budget(0, 0) // the money is the mandate's to spend again

	var verify struct{ OK bool }
	if code := e.as("usr_1", http.MethodGet, "/v1/ledger/verify", &verify); code != http.StatusOK || !verify.OK {
		t.Fatalf("ledger verify after a reversal: %d %+v", code, verify)
	}
	if code, r := e.undo("usr_1", p.ID); code != http.StatusConflict || r.Error != "already_reversed" {
		t.Fatalf("second undo: %d %+v", code, r)
	}
	if e.rail != nil && e.rail.refunds.Load() != 1 {
		t.Fatalf("%d refunds asked for", e.rail.refunds.Load())
	}
}

func TestUndoIsOnlyForTheOwnersSettledPayments(t *testing.T) {
	e := setup(t)
	p := e.settled("dairy@ybl", 12000, "order-1")

	if code, r := e.undo("usr_2", p.ID); code != http.StatusNotFound || r.Error != "not_found" {
		t.Fatalf("another user: %d %+v", code, r)
	}
	var x struct{ Error string }
	if code := e.signed(e.agentID, e.key, http.MethodPost, "/v1/intents/"+p.ID+"/undo", nil, &x); code != http.StatusForbidden {
		t.Fatalf("the agent undid its own payment: %d %+v", code, x)
	}
	parked := e.park("order-2")
	if code, r := e.undo("usr_1", parked.ID); code != http.StatusConflict || r.Error != "not_settled" {
		t.Fatalf("parked: %d %+v", code, r)
	}
	_, denied := e.pay("dairy@ybl", 90000, "order-3") // over the ₹800 per-payment cap
	if denied.State != "denied" || e.count(`SELECT count(*) FROM reversal_plans WHERE intent_id = $1`, denied.ID) != 0 {
		t.Fatalf("denied payment %s has a plan", denied.State)
	}
	if code, r := e.undo("usr_1", denied.ID); code != http.StatusConflict || r.Error != "not_settled" {
		t.Fatalf("denied: %d %+v", code, r)
	}
	if code, r := e.undo("usr_1", "int_nope"); code != http.StatusNotFound {
		t.Fatalf("unknown: %d %+v", code, r)
	}

	// After the window, the money stays where it went.
	e.reversals.Now = func() time.Time { return time.Now().Add(8 * 24 * time.Hour) }
	defer func() { e.reversals.Now = nil }()
	if code, r := e.undo("usr_1", p.ID); code != http.StatusConflict || r.Error != "undo_window_passed" {
		t.Fatalf("late: %d %+v", code, r)
	}
	if e.get(p.ID).State != "settled" {
		t.Fatal("state changed")
	}
}

func TestFailedRefundIsRetriedThenFlagged(t *testing.T) {
	e := setup(t)
	e.needFake()
	phone := e.newDevice("phone")
	e.pair(phone)
	ctx := context.Background()

	// One failure: the retry after the backoff works.
	a := e.settled("dairy@ybl", 12000, "order-1")
	e.rail.failRefunds.Store(1)
	code, r := e.undo("usr_1", a.ID)
	if code != http.StatusAccepted || r.Status != "planned" || r.Attempts != 1 || !strings.Contains(r.LastError, "REFUND_DECLINED") ||
		r.NextAttemptAt == nil {
		t.Fatalf("first attempt: %d %+v", code, r)
	}
	time.Sleep(40 * time.Millisecond)
	if n, err := e.reversals.RetryDue(ctx, 10); n != 1 || err != nil {
		t.Fatalf("retry: %d %v", n, err)
	}
	e.waitFor(a.ID, "reversed")
	if refs := e.count(`SELECT attempts FROM reversal_plans WHERE intent_id = $1`, a.ID); refs != 2 {
		t.Fatalf("%d attempts", refs)
	}

	// Three failures: flagged for a human, with an alert and an event.
	b := e.settled("dairy@ybl", 15000, "order-2")
	e.rail.failRefunds.Store(3)
	if code, r := e.undo("usr_1", b.ID); code != http.StatusAccepted || r.Status != "planned" {
		t.Fatalf("b first: %d %+v", code, r)
	}
	for i := 2; i <= 3; i++ {
		time.Sleep(time.Duration(20<<(i-2))*time.Millisecond + 20*time.Millisecond)
		if _, err := e.reversals.RetryDue(ctx, 10); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, func() bool {
			return e.count(`SELECT count(*) FROM reversal_plans WHERE intent_id = $1 AND attempts = $2 AND status <> 'executing'`, b.ID, i) == 1
		})
	}
	var status, lastErr string
	e.db.QueryRow(`SELECT status, last_error FROM reversal_plans WHERE intent_id = $1`, b.ID).Scan(&status, &lastErr)
	if status != "failed" || !strings.Contains(lastErr, "REFUND_DECLINED") {
		t.Fatalf("after three failures: %s %s", status, lastErr)
	}
	if n := e.count(`SELECT count(*) FROM outbox WHERE topic = 'piegen.reversal.failed'`); n != 1 {
		t.Fatalf("%d failure events", n)
	}
	waitUntil(t, func() bool {
		for _, m := range e.messages(phone) {
			if m.Kind == "alert" && m.Title == "Refund of ₹150.00 to dairy@ybl failed" {
				return true
			}
		}
		return false
	})
	if e.get(b.ID).State != "settled" {
		t.Fatal("a failed refund changed the payment")
	}
	time.Sleep(100 * time.Millisecond)
	if n, _ := e.reversals.RetryDue(ctx, 10); n != 0 {
		t.Fatalf("a flagged reversal was retried by itself: %d", n)
	}

	// The user can try again by hand.
	if code, r := e.undo("usr_1", b.ID); code != http.StatusOK || r.State != "reversed" || r.Attempts != 4 {
		t.Fatalf("by hand: %d %+v", code, r)
	}
	e.budget(0, 0)
}

func TestUndoWithNoAnswerFromTheRail(t *testing.T) {
	e := setup(t)
	e.needFake()
	p := e.settled("dairy@ybl", 12000, "order-1")

	e.rail.down.Store(true)
	code, r := e.undo("usr_1", p.ID)
	if code != http.StatusAccepted || r.Status != "executing" || r.RefundID != "" {
		t.Fatalf("rail down: %d %+v", code, r)
	}
	// While one attempt is open, pressing Undo again doesn't start another.
	if code, r := e.undo("usr_1", p.ID); code != http.StatusAccepted || r.Attempts != 1 {
		t.Fatalf("pressed twice: %d %+v", code, r)
	}
	e.rail.down.Store(false)
	time.Sleep(60 * time.Millisecond) // past Grace
	if n, err := e.reversals.RetryDue(context.Background(), 10); n != 1 || err != nil {
		t.Fatalf("retry: %d %v", n, err)
	}
	e.waitFor(p.ID, "reversed")
	if e.rail.refunds.Load() != 1 {
		t.Fatalf("%d refunds", e.rail.refunds.Load())
	}

	// A refund webhook the gateway never got is found by asking the rail.
	q := e.settled("dairy@ybl", 13000, "order-2")
	e.rail.dropWebhooks.Store(true)
	if code, r := e.undo("usr_1", q.ID); code != http.StatusAccepted || r.RefundID == "" {
		t.Fatalf("webhook lost: %d %+v", code, r)
	}
	e.rail.dropWebhooks.Store(false)
	time.Sleep(60 * time.Millisecond)
	if n, err := e.reversals.RetryDue(context.Background(), 10); n != 1 || err != nil {
		t.Fatalf("status check: %d %v", n, err)
	}
	if got := e.get(q.ID); got.State != "reversed" {
		t.Fatalf("after the status check: %s", got.State)
	}
}

// The task's bar: containing an agent with 10 payments reverses all the
// reversible ones.
func TestContainReversesEveryPayment(t *testing.T) {
	e := setup(t)
	e.bigMandate()
	var paid []string
	for i := range 10 {
		p := e.payOn("man_big", int64(10000+100*i), fmt.Sprintf("order-%d", i))
		paid = append(paid, e.waitFor(p.ID, "settled").ID)
	}
	parked := e.payOn("man_big", 60000, "order-big")
	if parked.State != "pending_approval" {
		t.Fatalf("parked: %+v", parked)
	}

	var x struct{ Error string }
	if code := e.as("usr_2", http.MethodPost, "/v1/agents/agt_shopper/contain", &x); code != http.StatusNotFound {
		t.Fatalf("another user contained it: %d", code)
	}
	if code := e.signed(e.agentID, e.key, http.MethodPost, "/v1/agents/agt_shopper/contain", nil, &x); code != http.StatusForbidden {
		t.Fatalf("the agent contained itself: %d", code)
	}

	var sum reversal.Summary
	if code := e.as("usr_1", http.MethodPost, "/v1/agents/agt_shopper/contain", &sum); code != http.StatusOK {
		t.Fatalf("contain: %d", code)
	}
	want := domain.Money(0)
	for i := range 10 {
		want += domain.Money(10000 + 100*i)
	}
	if len(sum.Reversed) != 10 || sum.Recovered != want || sum.Cancelled != 1 || len(sum.Failed) != 0 ||
		len(sum.Irreversible) != 0 || len(sum.Reversing) != 0 || sum.AlreadyRevoked {
		t.Fatalf("summary %+v", sum)
	}
	for _, id := range paid {
		if evs := e.ledger(id); strings.Join(evs, ",") != "settled,reversed" {
			t.Fatalf("%s ledger %v", id, evs)
		}
	}
	// Newest first.
	rows, _ := e.db.Query(`SELECT payload->>'intent_id' FROM outbox WHERE topic = 'piegen.reversal.started' ORDER BY id`)
	var order []string
	for rows.Next() {
		var id string
		rows.Scan(&id)
		order = append(order, id)
	}
	rows.Close()
	for i, id := range order {
		if id != paid[len(paid)-1-i] {
			t.Fatalf("reversal order %v, payments %v", order, paid)
		}
	}

	var status, via string
	e.db.QueryRow(`SELECT status FROM agents WHERE id = 'agt_shopper'`).Scan(&status)
	e.db.QueryRow(`SELECT decided_via FROM approvals WHERE intent_id = $1`, parked.ID).Scan(&via)
	if status != "revoked" || via != "contain" {
		t.Fatalf("agent %s, approval decided via %s", status, via)
	}
	var mb struct{ Spent, Held domain.Money }
	mb.Spent, mb.Held, _ = e.budgets.State(context.Background(), "man_big")
	if mb.Spent != 0 || mb.Held != 0 {
		t.Fatalf("man_big budget %+v", mb)
	}
	if n := e.count(`SELECT count(*) FROM outbox WHERE topic = 'piegen.agent.contained'`); n != 1 {
		t.Fatalf("%d contained events", n)
	}
	// Its signatures stop working at once.
	if code, _ := e.call(http.MethodGet, "/v1/intents/"+paid[0], nil); code != http.StatusForbidden {
		t.Fatalf("revoked agent read a payment: %d", code)
	}
	// Running it again is harmless and finds nothing left.
	sum = reversal.Summary{}
	if code := e.as("usr_1", http.MethodPost, "/v1/agents/agt_shopper/contain", &sum); code != http.StatusOK ||
		!sum.AlreadyRevoked || len(sum.Reversed) != 0 || sum.Cancelled != 0 {
		t.Fatalf("again: %d %+v", code, sum)
	}
	// A revoked agent can't be reinstated.
	if code := e.as("usr_1", http.MethodPost, "/v1/agents/agt_shopper/reinstate", &x); code != http.StatusConflict {
		t.Fatalf("reinstated a revoked agent: %d", code)
	}
}

func TestContainReversesLateSettlements(t *testing.T) {
	e := setup(t)
	e.needFake()
	e.rail.dropWebhooks.Store(true)
	_, p := e.pay("dairy@ybl", 12000, "order-1") // the rail settles it, but the gateway doesn't hear
	time.Sleep(60 * time.Millisecond)
	if p.State != "submitted" {
		t.Fatalf("in flight: %+v", p)
	}
	var sum reversal.Summary
	if code := e.as("usr_1", http.MethodPost, "/v1/agents/agt_shopper/contain", &sum); code != http.StatusOK || sum.InFlight != 1 {
		t.Fatalf("contain: %d %+v", code, sum)
	}
	e.rail.dropWebhooks.Store(false)
	e.reconcileAt(time.Minute) // finds it settled
	if n, err := e.reversals.RetryDue(context.Background(), 10); n != 1 || err != nil {
		t.Fatalf("late reversal: %d %v", n, err)
	}
	waitUntil(t, func() bool {
		var st string
		e.db.QueryRow(`SELECT state FROM payment_intents WHERE id = $1`, p.ID).Scan(&st)
		return st == "reversed"
	})
	var via string
	e.db.QueryRow(`SELECT requested_via FROM reversal_plans WHERE intent_id = $1`, p.ID).Scan(&via)
	if via != "contain" {
		t.Fatalf("requested via %q", via)
	}
}

func TestRefundDrill(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	url := e.railURL()
	drills := store.Reversals{DB: e.db}
	d := &reversal.Drill{Rail: &railsim.Client{BaseURL: url}, Store: drills, PayerVPA: "user@piegen",
		Poll: 10 * time.Millisecond, Timeout: 5 * time.Second}

	res := d.RunOnce(ctx)
	if len(res) != 1 || !res[0].OK || res[0].Inverse != "upi.refund" || res[0].RailTxnID == "" || res[0].RefundID == "" {
		t.Fatalf("drill: %+v", res)
	}
	if n := e.count(`SELECT count(*) FROM drills WHERE ok`); n != 1 {
		t.Fatalf("%d passing drills saved", n)
	}
	if n := e.count(`SELECT count(*) FROM outbox WHERE topic = 'piegen.drill.passed'`); n != 1 {
		t.Fatalf("%d drill events", n)
	}
	// The drill's own webhooks don't touch any payment.
	time.Sleep(100 * time.Millisecond)
	if n := e.count(`SELECT count(*) FROM payment_intents`); n != 0 {
		t.Fatalf("%d payments", n)
	}

	// Not due again for a week, so Run does nothing now.
	d.Every = 7 * 24 * time.Hour
	runCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	d.Run(runCtx, time.Hour)
	cancel()
	if n := e.count(`SELECT count(*) FROM drills`); n != 1 {
		t.Fatalf("Run drilled again: %d", n)
	}

	if e.rail == nil {
		return
	}
	e.rail.failRefunds.Store(1)
	res = d.RunOnce(ctx)
	if res[0].OK || !strings.Contains(res[0].Detail, "REFUND_DECLINED") {
		t.Fatalf("a broken refund path passed: %+v", res)
	}
	if n := e.count(`SELECT count(*) FROM outbox WHERE topic = 'piegen.drill.failed'`); n != 1 {
		t.Fatalf("%d failure events", n)
	}
}

func waitUntil(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestAgentReadsItsMandatesAndBudget(t *testing.T) {
	e := setup(t)
	e.bigMandate()
	exec(t, e.db, `INSERT INTO agents (id, user_id, name, public_key) VALUES ('agt_other', 'usr_2', 'other', decode(repeat('44', 32), 'hex'))`)
	exec(t, e.db, `INSERT INTO mandates (id, version, user_id, agent_id, purpose, total_cap_paise, per_txn_cap_paise,
		approval_threshold_paise, allowed_payees, valid_from, valid_until, signature)
		VALUES ('man_old', 1, 'usr_1', 'agt_shopper', 'last month', 100000, 10000, 5000,
		'{dairy@ybl}', now() - interval '40 days', now() - interval '10 days', decode(repeat('33', 64), 'hex')),
		('man_theirs', 1, 'usr_2', 'agt_other', 'not yours', 100000, 10000, 5000,
		'{dairy@ybl}', now() - interval '1 hour', now() + interval '1 day', decode(repeat('33', 64), 'hex'))`)

	var list struct{ Mandates []api.MandateJSON }
	if code := e.signed(e.agentID, e.key, http.MethodGet, "/v1/agents/me/mandates", nil, &list); code != http.StatusOK {
		t.Fatalf("list: %d", code)
	}
	var ids []string
	for _, m := range list.Mandates {
		ids = append(ids, m.ID)
		if m.Signature != "" || m.UserID != "" {
			t.Fatalf("list leaks %+v", m)
		}
	}
	if strings.Join(ids, ",") != "man_big,man_weekly01" {
		t.Fatalf("mandates %v", ids)
	}

	e.settled("dairy@ybl", 12000, "order-1")
	e.park("order-2") // ₹600 held
	var b api.BudgetJSON
	if code := e.signed(e.agentID, e.key, http.MethodGet, "/v1/mandates/man_weekly01/budget", nil, &b); code != http.StatusOK ||
		b.SpentPaise != 12000 || b.HeldPaise != 60000 || b.RemainingPaise != 200000-72000 || !b.Usable || b.PerTxnCapPaise != 80000 {
		t.Fatalf("budget: %d %+v", code, b)
	}
	var x struct{ Error string }
	if code := e.signed(e.agentID, e.key, http.MethodGet, "/v1/mandates/man_theirs/budget", nil, &x); code != http.StatusNotFound {
		t.Fatalf("another agent's budget: %d", code)
	}
	if code := e.as("usr_1", http.MethodGet, "/v1/agents/me/mandates", &x); code != http.StatusForbidden {
		t.Fatalf("a user key on an agent route: %d", code)
	}
}
