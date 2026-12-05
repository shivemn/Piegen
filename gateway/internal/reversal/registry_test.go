package reversal

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/intents"
)

func TestPlanFor(t *testing.T) {
	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	rec := intents.Record{Intent: domain.Intent{ID: "int_1", Amount: domain.Rupees(450)}}

	p := PlanFor(ActionPay, rec, at, 0)
	if p.Kind != domain.ReversalRefund || p.Status != domain.ReversalPlanned || !p.ReversibleUntil.Equal(at.Add(DefaultWindow)) {
		t.Fatalf("pay plan %+v", p)
	}
	var st Steps
	if err := json.Unmarshal(p.Steps, &st); err != nil || st != (Steps{Action: "upi.pay", Inverse: "upi.refund", AmountPaise: 45000}) {
		t.Fatalf("steps %s %v", p.Steps, err)
	}
	if !p.CanUndo(at.Add(time.Hour)) || p.CanUndo(at.Add(DefaultWindow)) {
		t.Fatal("window not applied")
	}
	if p := PlanFor(ActionPay, rec, at, time.Hour); !p.ReversibleUntil.Equal(at.Add(time.Hour)) {
		t.Fatalf("custom window %s", p.ReversibleUntil)
	}

	none := PlanFor("bank.wire", rec, at, 0)
	if none.Kind != domain.ReversalNone || !none.ReversibleUntil.IsZero() || none.CanUndo(at) {
		t.Fatalf("an unknown action got an inverse: %+v", none)
	}
	if _, ok := Lookup("bank.wire"); ok {
		t.Fatal("lookup found an unknown action")
	}
}
