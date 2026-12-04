//go:build integration

package e2e

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/shivemn/piegen/gateway/internal/api"
)

// as sends a request signed by a user.
func (e *env) as(user, method, path string, out any) int {
	e.t.Helper()
	return e.signed(user, e.users[user], method, path, nil, out)
}

// park makes a payment over the ₹500 approval threshold.
func (e *env) park(key string) api.IntentJSON {
	e.t.Helper()
	_, out := e.pay("dairy@ybl", 60000, key)
	if out.State != "pending_approval" {
		e.t.Fatalf("not parked: %+v", out)
	}
	return out
}

func TestInboxListsParkedPayments(t *testing.T) {
	e := setup(t)
	p := e.park("order-1")
	var inbox struct{ Approvals []api.ApprovalJSON }
	if code := e.as("usr_1", http.MethodGet, "/v1/approvals", &inbox); code != http.StatusOK || len(inbox.Approvals) != 1 {
		t.Fatalf("inbox: %d %+v", code, inbox)
	}
	a := inbox.Approvals[0]
	if a.IntentID != p.ID || a.Amount != "₹600.00" || a.Status != "pending" || !slices.Contains(a.Reasons, "over_approval_threshold") ||
		a.ExpiresAt.Sub(a.CreatedAt) != 10*time.Minute {
		t.Fatalf("approval %+v", a)
	}
	// Another user sees nothing and can't touch it.
	var other struct{ Approvals []api.ApprovalJSON }
	e.as("usr_2", http.MethodGet, "/v1/approvals", &other)
	if len(other.Approvals) != 0 {
		t.Fatalf("usr_2 sees %+v", other)
	}
	for _, path := range []string{"/v1/approvals/" + p.ID} {
		if code := e.as("usr_2", http.MethodGet, path, &struct{}{}); code != http.StatusNotFound {
			t.Fatalf("usr_2 get: %d", code)
		}
	}
	if code := e.as("usr_2", http.MethodPost, "/v1/approvals/"+p.ID+"/approve", &struct{}{}); code != http.StatusNotFound {
		t.Fatalf("usr_2 approve: %d", code)
	}
	e.budget(0, 60000)
	// Agents cannot approve their own payments.
	if code := e.signed(e.agentID, e.key, http.MethodPost, "/v1/approvals/"+p.ID+"/approve", nil, &struct{}{}); code != http.StatusForbidden && code != http.StatusUnauthorized {
		t.Fatalf("agent approved its own payment: %d", code)
	}
}

func TestApprovedPaymentIsSent(t *testing.T) {
	e := setup(t)
	p := e.park("order-1")
	var out api.IntentJSON
	if code := e.as("usr_1", http.MethodPost, "/v1/approvals/"+p.ID+"/approve", &out); code != http.StatusOK ||
		(out.State != "submitted" && out.State != "settled") {
		t.Fatalf("approve: %d %+v", code, out)
	}
	e.waitFor(p.ID, "settled")
	if evs := e.ledger(p.ID); !slices.Equal(evs, []string{"approved", "settled"}) {
		t.Fatalf("ledger %v", evs)
	}
	e.budget(60000, 0)
	if code := e.as("usr_1", http.MethodPost, "/v1/approvals/"+p.ID+"/deny", &struct{}{}); code != http.StatusConflict {
		t.Fatalf("second decision: %d", code)
	}
}

func TestDeniedPaymentFreesItsHold(t *testing.T) {
	e := setup(t)
	p := e.park("order-1")
	var out api.IntentJSON
	if code := e.as("usr_1", http.MethodPost, "/v1/approvals/"+p.ID+"/deny", &out); code != http.StatusOK || out.State != "denied" {
		t.Fatalf("deny: %d %+v", code, out)
	}
	if evs := e.ledger(p.ID); !slices.Equal(evs, []string{"denied"}) {
		t.Fatalf("ledger %v", evs)
	}
	e.budget(0, 0)
}

// Task 28's bar: an expired approval releases its hold.
func TestExpiredApprovalReleasesItsHold(t *testing.T) {
	e := setup(t)
	p := e.park("order-1")
	e.budget(0, 60000)

	e.reconcileAt(9 * time.Minute)
	e.budget(0, 60000) // not yet

	if rep := e.reconcileAt(10*time.Minute + time.Second); rep.Expired != 1 {
		t.Fatalf("report %+v", rep)
	}
	e.budget(0, 0)
	if got := e.get(p.ID); got.State != "expired" {
		t.Fatalf("payment %s", got.State)
	}
	var a api.ApprovalJSON
	e.as("usr_1", http.MethodGet, "/v1/approvals/"+p.ID, &a)
	if a.Status != "expired" || a.DecidedVia != "expiry" {
		t.Fatalf("approval %+v", a)
	}
	if code := e.as("usr_1", http.MethodPost, "/v1/approvals/"+p.ID+"/approve", &struct{}{}); code != http.StatusConflict && code != http.StatusGone {
		t.Fatalf("approving an expired payment: %d", code)
	}
	if evs := e.ledger(p.ID); len(evs) != 0 {
		t.Fatalf("an expired approval moved no money, so no ledger row: %v", evs)
	}
}

// Between expiry and the reconciler's next pass, the approval is already
// refused: the clock decides, not the sweep.
func TestApprovingAfterExpiryBeforeTheSweep(t *testing.T) {
	e := setup(t)
	p := e.park("order-1")
	exec(t, e.db, `ALTER TABLE approvals DISABLE TRIGGER USER`)
	exec(t, e.db, `UPDATE approvals SET created_at = now() - interval '20 minutes', expires_at = now() - interval '1 second' WHERE intent_id = $1`, p.ID)
	exec(t, e.db, `ALTER TABLE approvals ENABLE TRIGGER USER`)
	if code := e.as("usr_1", http.MethodPost, "/v1/approvals/"+p.ID+"/approve", &struct{}{}); code != http.StatusGone {
		t.Fatalf("approve after expiry: %d", code)
	}
	if got := e.get(p.ID); got.State != "pending_approval" {
		t.Fatalf("state %s: the sweep, not the refusal, expires it", got.State)
	}
}
