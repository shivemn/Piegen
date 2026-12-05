package approvals

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/shivemn/piegen/gateway/internal/budget"
	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/intents"
)

var ctx = context.Background()

type fakeStore struct {
	err     error
	decided []bool
}

func (f *fakeStore) Pending(context.Context, string, time.Time) ([]View, error) { return nil, nil }
func (f *fakeStore) Get(context.Context, string, string) (View, error)          { return View{}, nil }
func (f *fakeStore) Decide(_ context.Context, _, id string, approve bool, via string, _ time.Time) (intents.Record, error) {
	if f.err != nil {
		return intents.Record{}, f.err
	}
	f.decided = append(f.decided, approve)
	st := domain.StateDenied
	if approve {
		st = domain.StateAuthorised
	}
	return intents.Record{Intent: domain.Intent{ID: id, MandateID: "man_1", State: st}}, nil
}

func (f *fakeStore) ByIntent(context.Context, string) (View, error)              { return View{}, nil }
func (f *fakeStore) AddToken(context.Context, string, [32]byte, time.Time) error { return nil }
func (f *fakeStore) ViewByToken(context.Context, string, [32]byte, time.Time) (View, error) {
	return View{}, f.err
}
func (f *fakeStore) DecideWithToken(ctx context.Context, id string, _ [32]byte, approve bool, at time.Time) (intents.Record, error) {
	return f.Decide(ctx, "usr_1", id, approve, ViaPush, at)
}

type fakeRail struct {
	sent []string
	err  error
}

func (f *fakeRail) Submit(_ context.Context, rec intents.Record) (intents.Record, error) {
	f.sent = append(f.sent, rec.ID)
	rec.State = domain.StateSubmitted
	return rec, f.err
}

type fakeBudget struct{ released []string }

func (f *fakeBudget) Release(_ context.Context, _, id string) (budget.Outcome, domain.Money, error) {
	f.released = append(f.released, id)
	return budget.Released, 0, nil
}

func TestApproveSendsDenyReleases(t *testing.T) {
	st, rail, b := &fakeStore{}, &fakeRail{}, &fakeBudget{}
	s := &Service{Store: st, Payments: rail, Budget: b}

	rec, err := s.Approve(ctx, "usr_1", "int_a", ViaInbox, "")
	if err != nil || rec.State != domain.StateSubmitted || len(rail.sent) != 1 || len(b.released) != 0 {
		t.Fatalf("approve: %+v %v sent %v released %v", rec, err, rail.sent, b.released)
	}
	rec, err = s.Deny(ctx, "usr_1", "int_b", ViaPush)
	if err != nil || rec.State != domain.StateDenied || len(rail.sent) != 1 || len(b.released) != 1 {
		t.Fatalf("deny: %+v %v sent %v released %v", rec, err, rail.sent, b.released)
	}
}

func TestRailTroubleAfterApprovalIsNotTheUsersProblem(t *testing.T) {
	s := &Service{Store: &fakeStore{}, Payments: &fakeRail{err: errors.New("rail down")}, Budget: &fakeBudget{}}
	if _, err := s.Approve(ctx, "usr_1", "int_a", ViaInbox, ""); err != nil {
		t.Fatalf("the approval stands; the reconciler sends it later: %v", err)
	}
}

func TestRefusalsChangeNothing(t *testing.T) {
	for _, refusal := range []error{ErrNotFound, ErrDecided, ErrExpired} {
		rail, b := &fakeRail{}, &fakeBudget{}
		s := &Service{Store: &fakeStore{err: refusal}, Payments: rail, Budget: b}
		_, err1 := s.Approve(ctx, "usr_1", "int_a", ViaInbox, "")
		_, err2 := s.Deny(ctx, "usr_1", "int_a", ViaInbox)
		if !errors.Is(err1, refusal) || !errors.Is(err2, refusal) || len(rail.sent)+len(b.released) != 0 {
			t.Fatalf("%v: %v %v", refusal, err1, err2)
		}
	}
}

func TestTokenPathsDoTheSameAfterwards(t *testing.T) {
	rail, b := &fakeRail{}, &fakeBudget{}
	s := &Service{Store: &fakeStore{}, Payments: rail, Budget: b}
	if rec, err := s.ApproveWithToken(ctx, "int_a", "tok", ""); err != nil || rec.State != domain.StateSubmitted {
		t.Fatalf("approve: %+v %v", rec, err)
	}
	if rec, err := s.DenyWithToken(ctx, "int_b", "tok"); err != nil || rec.State != domain.StateDenied {
		t.Fatalf("deny: %+v %v", rec, err)
	}
	if len(rail.sent) != 1 || len(b.released) != 1 {
		t.Fatalf("sent %v released %v", rail.sent, b.released)
	}
	if HashToken("a") == HashToken("b") {
		t.Fatal("hash collision")
	}
}
