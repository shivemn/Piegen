// Package reversal undoes payments. Every payment gets a reversal plan in
// the same transaction as its decision, before money moves; undo runs that
// plan, the kill switch runs it for every payment an agent made, and a
// weekly drill proves each inverse still works.
package reversal

import (
	"encoding/json"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/intents"
)

// Inverse is how one kind of action is taken back.
type Inverse struct {
	Action  string              // what the agent did, e.g. "upi.pay"
	Inverse string              // what undoes it, e.g. "upi.refund"
	Kind    domain.ReversalKind // how the gateway runs it
}

// Registry lists every action the gateway knows how to undo. An action not
// listed is irreversible.
var Registry = []Inverse{
	{Action: ActionPay, Inverse: "upi.refund", Kind: domain.ReversalRefund},
}

// ActionPay is a UPI payment, the only action agents take today.
const ActionPay = "upi.pay"

// DefaultWindow is how long a payment stays reversible.
const DefaultWindow = 7 * 24 * time.Hour

// Lookup returns the inverse of an action.
func Lookup(action string) (Inverse, bool) {
	for _, inv := range Registry {
		if inv.Action == action {
			return inv, true
		}
	}
	return Inverse{}, false
}

// Steps is a plan's recorded steps.
type Steps struct {
	Action      string `json:"action"`
	Inverse     string `json:"inverse,omitempty"`
	AmountPaise int64  `json:"amount_paise"`
}

// PlanFor chooses the reversal plan for a payment decided at at. The
// refund's transaction id isn't known yet: it is the payment's rail
// transaction, read when the plan runs.
func PlanFor(action string, rec intents.Record, at time.Time, window time.Duration) domain.ReversalPlan {
	if window <= 0 {
		window = DefaultWindow
	}
	p := domain.ReversalPlan{IntentID: rec.ID, Kind: domain.ReversalNone, Status: domain.ReversalPlanned}
	st := Steps{Action: action, AmountPaise: int64(rec.Amount)}
	if inv, ok := Lookup(action); ok {
		p.Kind, st.Inverse = inv.Kind, inv.Inverse
		p.ReversibleUntil = at.Add(window)
	}
	p.Steps, _ = json.Marshal(st)
	return p
}
