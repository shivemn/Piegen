//go:build integration

package e2e

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/rail"
)

// outcome is what a scenario left behind, in terms every rail shares.
type outcome struct {
	States []string // each payment's final state
	Ledger []string // each payment's ledger events, joined
	Spent  int64    // the mandate's budget afterwards
	Held   int64
}

// A parity scenario runs one story through the gateway on the rail it is
// given. The same story must end the same way on every rail.
type scenario struct {
	name string
	run  func(e *env) outcome
}

// declined is a payment the payer's side refuses: on the simulator's fake,
// a payee whose bank declines; on Razorpay, a reserved test amount.
func (e *env) declined() (payee string, paise int64) {
	if e.on == onRailsim {
		return "pharmacy@okhdfc", 30000
	}
	return "dairy@ybl", 302 // failure@razorpay declines ₹3.02 as "payer cancelled"
}

func (e *env) outcome(ids ...string) outcome {
	e.t.Helper()
	var o outcome
	for _, id := range ids {
		o.States = append(o.States, e.get(id).State)
		o.Ledger = append(o.Ledger, strings.Join(e.ledger(id), ","))
	}
	s, h, err := e.budgets.State(context.Background(), "man_weekly01")
	if err != nil {
		e.t.Fatal(err)
	}
	o.Spent, o.Held = int64(s), int64(h)
	return o
}

func (e *env) checkRailID(p string) {
	e.t.Helper()
	id := e.get(p).RailTxnID
	want := "pay_"
	switch {
	case e.on == onRailsim:
		want = "txn_"
	case e.on == onCheckout || (e.on == onRazorpayLive && os.Getenv("PIEGEN_TEST_RAZORPAY_FLOW") != "s2s"):
		want = "plink_"
	}
	if !strings.HasPrefix(id, want) {
		e.t.Fatalf("rail transaction %q on %s", id, e.on)
	}
}

var scenarios = []scenario{
	{"a payment settles", func(e *env) outcome {
		_, p := e.pay("dairy@ybl", 12000, "parity-1")
		e.waitFor(p.ID, "settled")
		e.checkRailID(p.ID)
		return e.outcome(p.ID)
	}},
	{"the payer's side declines", func(e *env) outcome {
		if e.on == onRailsim && e.rail == nil {
			e.t.Skip("the live simulator declines through its fault switches")
		}
		payee, paise := e.declined()
		_, p := e.pay(payee, paise, "parity-2")
		e.waitFor(p.ID, "failed")
		return e.outcome(p.ID)
	}},
	{"a payee the rail doesn't serve fails", func(e *env) outcome {
		_, p := e.pay("nobody@ybl", 5000, "parity-3")
		e.waitFor(p.ID, "failed")
		return e.outcome(p.ID)
	}},
	{"undo refunds the payment", func(e *env) outcome {
		_, p := e.pay("dairy@ybl", 15000, "parity-4")
		e.waitFor(p.ID, "settled")
		if code, out := e.undo("usr_1", p.ID); code != http.StatusOK && code != http.StatusAccepted {
			e.t.Fatalf("undo: %d %+v", code, out)
		}
		if e.get(p.ID).State != "reversed" { // a refund still on its way: ask the rail, as the reconciler would
			e.waitUntil(func() bool {
				_, _ = e.reversals.RetryDue(context.Background(), 10)
				return e.get(p.ID).State == "reversed"
			})
		}
		return e.outcome(p.ID)
	}},
	{"a retried submit pays once", func(e *env) outcome {
		_, p := e.pay("dairy@ybl", 9900, "parity-5")
		got := e.waitFor(p.ID, "settled")
		again, err := e.payments.Rail.Submit(context.Background(), rail.Payment{ClientRef: p.ID, PayerVPA: "user@piegen",
			PayeeVPA: "dairy@ybl", Amount: domain.Money(9900), Note: "weekly shop"})
		if err != nil || again.ID != got.RailTxnID {
			e.t.Fatalf("second submit: %+v, %v; first was %s", again, err, got.RailTxnID)
		}
		return e.outcome(p.ID)
	}},
}

// TestRailParity runs every scenario on the simulator and on Razorpay (its
// fake, and the real test mode when keys are set) and requires the same
// outcome from each.
func TestRailParity(t *testing.T) {
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			got := map[railKind]outcome{}
			for _, on := range []railKind{onRailsim, onRazorpay, onCheckout, onRazorpayLive} {
				t.Run(string(on), func(t *testing.T) {
					got[on] = sc.run(setupOn(t, on))
				})
			}
			base, ok := got[onRailsim]
			if !ok {
				return
			}
			for on, o := range got {
				if !reflect.DeepEqual(o, base) {
					t.Errorf("%s ended differently:\n  railsim: %s\n  %s: %s", on, show(base), on, show(o))
				}
			}
		})
	}
}

func show(o outcome) string {
	return fmt.Sprintf("states %v, ledger %v, budget spent %d held %d", o.States, o.Ledger, o.Spent, o.Held)
}

// waitUntil polls ok for as long as this env's rail may take.
func (e *env) waitUntil(ok func() bool) {
	e.t.Helper()
	deadline := time.Now().Add(e.patience)
	for !ok() {
		if time.Now().After(deadline) {
			e.t.Fatal("timed out")
		}
		time.Sleep(200 * time.Millisecond)
	}
}
