package rail_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/shivemn/piegen/gateway/internal/rail"
)

// stub is a rail that records what it was asked.
type stub struct {
	name, prefix string
	payees       []rail.Payee
	err          error
	asked        []string
}

func (s *stub) Name() string { return s.name }
func (s *stub) Owns(id string) bool {
	return s.prefix != "" && strings.HasPrefix(id, s.prefix)
}
func (s *stub) Submit(_ context.Context, p rail.Payment) (rail.Txn, error) {
	s.asked = append(s.asked, "submit "+p.PayeeVPA)
	return rail.Txn{ID: s.prefix + "1", ClientRef: p.ClientRef}, nil
}
func (s *stub) Status(_ context.Context, id string) (rail.Txn, error) {
	s.asked = append(s.asked, "status "+id)
	return rail.Txn{ID: id}, nil
}
func (s *stub) Refund(_ context.Context, r rail.RefundRequest) (rail.Refund, error) {
	s.asked = append(s.asked, "refund "+r.TxnID)
	return rail.Refund{ID: s.prefix + "r1", TxnID: r.TxnID}, nil
}
func (s *stub) RefundStatus(_ context.Context, id string) (rail.Refund, error) {
	s.asked = append(s.asked, "refund status "+id)
	return rail.Refund{ID: id}, nil
}
func (s *stub) Payees(context.Context) ([]rail.Payee, error) { return s.payees, s.err }

func TestRouterSendsEachPaymentToItsPayeesRail(t *testing.T) {
	sim := &stub{name: "railsim", payees: []rail.Payee{{VPA: "dairy@ybl"}, {VPA: "grocer@okaxis"}}}
	rzp := &stub{name: "razorpay", prefix: "pay_", payees: []rail.Payee{{VPA: "grocer@okaxis", Category: "groceries"}}}
	r := &rail.Router{Default: sim, Others: []rail.Full{rzp}}
	ctx := context.Background()

	tx, _ := r.Submit(ctx, rail.Payment{ClientRef: "a", PayeeVPA: "Grocer@OKAXIS"})
	if tx.Rail != "razorpay" || len(rzp.asked) != 1 {
		t.Fatalf("razorpay payee went to %q", tx.Rail)
	}
	tx, _ = r.Submit(ctx, rail.Payment{ClientRef: "b", PayeeVPA: "dairy@ybl"})
	if tx.Rail != "railsim" {
		t.Fatalf("simulator payee went to %q", tx.Rail)
	}
	if tx, _ := r.Status(ctx, "pay_9"); tx.Rail != "razorpay" {
		t.Fatalf("pay_ id went to %q", tx.Rail)
	}
	if tx, _ := r.Status(ctx, "txn_9"); tx.Rail != "railsim" {
		t.Fatalf("txn_ id went to %q", tx.Rail)
	}
	if rf, _ := r.Refund(ctx, rail.RefundRequest{TxnID: "pay_9"}); rf.Rail != "razorpay" {
		t.Fatalf("refund went to %q", rf.Rail)
	}

	ps, _ := r.Payees(ctx)
	if len(ps) != 2 {
		t.Fatalf("payees %+v: each payee should appear once", ps)
	}
	if r.Name() != "railsim+razorpay" {
		t.Fatal(r.Name())
	}
}

func TestRouterWontGuessWhenARailIsDown(t *testing.T) {
	sim := &stub{name: "railsim"}
	rzp := &stub{name: "razorpay", prefix: "pay_", err: errors.New("down")}
	r := &rail.Router{Default: sim, Others: []rail.Full{rzp}}
	if _, err := r.Submit(context.Background(), rail.Payment{PayeeVPA: "grocer@okaxis"}); err == nil || len(sim.asked) != 0 {
		t.Fatalf("paid over the default rail while another couldn't say: %v %v", err, sim.asked)
	}
}
