//go:build integration

package e2e

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/shivemn/piegen/gateway/internal/intents"
	"github.com/shivemn/piegen/gateway/internal/reconcile"
	"github.com/shivemn/piegen/gateway/internal/store"
)

// reconcileAt runs one reconciler pass as if the clock read now+shift.
func (e *env) reconcileAt(shift time.Duration) reconcile.Report {
	e.t.Helper()
	r := &reconcile.Reconciler{
		Store: store.Reconcile{DB: e.db}, Decider: e.decider, Payments: e.payments, Budget: e.budgets,
		Now: func() time.Time { return time.Now().Add(shift) },
	}
	rep := r.RunOnce(context.Background())
	if rep.Errors > 0 && e.rail != nil && !e.rail.down.Load() {
		e.t.Fatalf("reconcile errors: %+v", rep)
	}
	return rep
}

// The task's bar: a deleted Redis key is rebuilt correctly.
func TestDeletedBudgetIsRebuiltFromPostgres(t *testing.T) {
	e := setup(t)
	_, paid := e.pay("dairy@ybl", 12000, "order-1")
	e.waitFor(paid.ID, "settled")
	_, big := e.pay("dairy@ybl", 60000, "order-2") // held, waiting for approval
	if big.State != "pending_approval" {
		t.Fatalf("big: %s", big.State)
	}
	e.budget(12000, 60000)
	if rep := e.reconcileAt(0); rep.BudgetsRebuilt != 0 || rep.BudgetsChecked != 1 {
		t.Fatalf("a correct budget was rebuilt: %+v", rep)
	}

	e.redis.Del("budget:{man_weekly01}")
	e.redis.Del("holds:{man_weekly01}")
	e.budget(0, 0) // Redis forgot everything

	if rep := e.reconcileAt(0); rep.BudgetsRebuilt != 1 {
		t.Fatalf("report %+v", rep)
	}
	e.budget(12000, 60000)

	// The rebuilt budget enforces the cap: 2,000 - 120 - 600 leaves 1,280.
	_, ok := e.pay("dairy@ybl", 50000, "order-3")
	_, over := e.pay("dairy@ybl", 79000, "order-4")
	if ok.State != "submitted" && ok.State != "settled" {
		t.Fatalf("within budget: %s %v", ok.State, ok.Decision)
	}
	if over.State != "denied" || over.Decision.Reasons[len(over.Decision.Reasons)-1] != "over_budget" {
		t.Fatalf("over budget: %s %v", over.State, over.Decision)
	}

	// The settle marker came back too: a late duplicate webhook can't count int_1 twice.
	e.waitFor(ok.ID, "settled")
	e.budget(62000, 60000)
	e.redis.HSet("budget:{man_weekly01}", "spent", "1") // drift
	if rep := e.reconcileAt(0); rep.BudgetsRebuilt != 1 {
		t.Fatalf("drift not repaired: %+v", rep)
	}
	e.budget(62000, 60000)
}

func TestLostWebhookIsRecovered(t *testing.T) {
	e := setup(t)
	if e.rail == nil {
		t.Skip("needs the fake rail")
	}
	e.rail.dropWebhooks.Store(true)
	_, out := e.pay("dairy@ybl", 12000, "order-1")
	time.Sleep(100 * time.Millisecond) // the rail has settled; the gateway wasn't told
	if got := e.get(out.ID); got.State != "submitted" {
		t.Fatalf("state %s", got.State)
	}
	e.reconcileAt(0) // too fresh: left alone
	if got := e.get(out.ID); got.State != "submitted" {
		t.Fatalf("fresh payment touched: %s", got.State)
	}
	if rep := e.reconcileAt(time.Minute); rep.Refreshed != 1 {
		t.Fatalf("report %+v", rep)
	}
	e.waitFor(out.ID, "settled")
	e.budget(12000, 0)
}

func TestRailDownAtSubmitIsRecovered(t *testing.T) {
	e := setup(t)
	if e.rail == nil {
		t.Skip("needs the fake rail")
	}
	e.rail.down.Store(true)
	code, out := e.pay("dairy@ybl", 12000, "order-1")
	if code != http.StatusCreated || out.State != "submitted" || out.RailTxnID != "" {
		t.Fatalf("pay with the rail down: %d %+v", code, out)
	}
	e.budget(0, 12000) // still held: the money may move

	e.reconcileAt(5 * time.Minute) // still down: becomes pending_check
	if got := e.get(out.ID); got.State != "pending_check" {
		t.Fatalf("state %s", got.State)
	}
	e.rail.down.Store(false)
	e.reconcileAt(10 * time.Minute) // later than the shifted clock of the last pass
	e.waitFor(out.ID, "settled")
	e.budget(12000, 0)
}

func TestUndecidedPaymentIsDecidedAndSent(t *testing.T) {
	e := setup(t)
	// Recorded but never decided, as when Redis was down during the request.
	rec, _, err := (&intents.Service{Store: store.Intents{DB: e.db}}).Create(context.Background(), "agt_shopper",
		intents.Request{MandateID: "man_weekly01", PayeeVPA: "dairy@ybl", AmountPaise: 12000, IdempotencyKey: "order-1"})
	if err != nil {
		t.Fatal(err)
	}
	if rep := e.reconcileAt(time.Minute); rep.Decided != 1 || rep.Submitted != 1 {
		t.Fatalf("report %+v", rep)
	}
	got := e.waitFor(rec.ID, "settled")
	if got.Decision == nil || got.Decision.Verdict != "allow" {
		t.Fatalf("decision %+v", got.Decision)
	}
}

func TestUnansweredApprovalExpires(t *testing.T) {
	e := setup(t)
	_, big := e.pay("dairy@ybl", 60000, "order-1")
	e.budget(0, 60000)
	if rep := e.reconcileAt(14 * time.Minute); rep.Expired != 0 {
		t.Fatalf("expired early: %+v", rep)
	}
	if rep := e.reconcileAt(16 * time.Minute); rep.Expired != 1 {
		t.Fatalf("report %+v", rep)
	}
	if got := e.get(big.ID); got.State != "expired" {
		t.Fatalf("state %s", got.State)
	}
	e.budget(0, 0)
}
