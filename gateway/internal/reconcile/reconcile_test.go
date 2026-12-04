package reconcile

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/shivemn/piegen/gateway/internal/budget"
	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/intents"
	"github.com/shivemn/piegen/gateway/internal/pipeline"
)

var ctx = context.Background()

type fakeStore struct {
	recs    []intents.Record
	money   []MoneyRow
	expired []string
	checked []string
	listErr error
}

func (f *fakeStore) Stale(_ context.Context, s domain.State, before time.Time, limit int) ([]intents.Record, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	var out []intents.Record
	for _, r := range f.recs {
		if r.State == s && r.UpdatedAt.Before(before) && len(out) < limit {
			out = append(out, r)
		}
	}
	return out, nil
}
func (f *fakeStore) MarkPendingCheck(_ context.Context, id string, _ time.Time) (bool, error) {
	f.checked = append(f.checked, id)
	return true, nil
}

// Approvals in the fake expire 10 minutes after the payment was parked.
func (f *fakeStore) DueApprovals(_ context.Context, now time.Time, limit int) ([]intents.Record, error) {
	var out []intents.Record
	for _, r := range f.recs {
		if r.State == domain.StatePendingApproval && !r.UpdatedAt.Add(10*time.Minute).After(now) && len(out) < limit {
			out = append(out, r)
		}
	}
	return out, nil
}
func (f *fakeStore) ExpireApproval(_ context.Context, id string, _ time.Time) (bool, error) {
	f.expired = append(f.expired, id)
	return true, nil
}
func (f *fakeStore) LiveMandates(context.Context, time.Time) ([]string, error) {
	return []string{"man_1"}, nil
}
func (f *fakeStore) MandateMoney(context.Context, string) ([]MoneyRow, error) { return f.money, nil }

type fakeDecider struct{ calls int }

func (d *fakeDecider) Decide(_ context.Context, rec intents.Record) (pipeline.Result, error) {
	d.calls++
	rec.State = domain.StateAuthorised
	return pipeline.Result{Record: rec}, nil
}

type fakePayments struct {
	submitted, refreshed []string
	refreshErr           error
}

func (p *fakePayments) Submit(_ context.Context, rec intents.Record) (intents.Record, error) {
	p.submitted = append(p.submitted, rec.ID)
	return rec, nil
}
func (p *fakePayments) Refresh(_ context.Context, rec intents.Record) (intents.Record, error) {
	p.refreshed = append(p.refreshed, rec.ID)
	return rec, p.refreshErr
}

var now = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

func rec(id string, s domain.State, age time.Duration) intents.Record {
	return intents.Record{Intent: domain.Intent{ID: id, MandateID: "man_1", State: s, Amount: 100, UpdatedAt: now.Add(-age)}}
}

func fixture(t *testing.T, st *fakeStore) (*Reconciler, *budget.Budgets, *fakeDecider, *fakePayments) {
	t.Helper()
	b := budget.New(redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()}), budget.Config{})
	b.Now = func() time.Time { return now }
	d, p := &fakeDecider{}, &fakePayments{}
	return &Reconciler{Store: st, Decider: d, Payments: p, Budget: b, Now: func() time.Time { return now }}, b, d, p
}

func TestEachStuckStateGetsItsJob(t *testing.T) {
	st := &fakeStore{recs: []intents.Record{
		rec("int_new", domain.StateReceived, 5*time.Second), // too fresh
		rec("int_rcv", domain.StateReceived, time.Minute),
		rec("int_auth", domain.StateAuthorised, time.Minute),
		rec("int_sub", domain.StateSubmitted, time.Minute),
		rec("int_old", domain.StateSubmitted, 3*time.Minute),
		rec("int_chk", domain.StatePendingCheck, time.Hour),
		rec("int_appr", domain.StatePendingApproval, 10*time.Minute),
		rec("int_wait", domain.StatePendingApproval, 9*time.Minute),
	}}
	r, _, d, p := fixture(t, st)
	rep := r.RunOnce(ctx)

	if d.calls != 1 || rep.Decided != 1 {
		t.Errorf("decided %d", d.calls)
	}
	if want := []string{"int_rcv", "int_auth"}; !equal(p.submitted, want) {
		t.Errorf("submitted %v, want %v", p.submitted, want)
	}
	if want := []string{"int_sub", "int_old", "int_chk"}; !equal(p.refreshed, want) {
		t.Errorf("refreshed %v, want %v", p.refreshed, want)
	}
	if want := []string{"int_old"}; !equal(st.checked, want) {
		t.Errorf("pending_check %v, want %v", st.checked, want)
	}
	if want := []string{"int_appr"}; !equal(st.expired, want) {
		t.Errorf("expired %v, want %v", st.expired, want)
	}
	if rep.Errors != 0 {
		t.Errorf("errors %d", rep.Errors)
	}
}

func TestRailErrorsAreCountedNotFatal(t *testing.T) {
	st := &fakeStore{recs: []intents.Record{rec("int_a", domain.StateSubmitted, 3*time.Minute), rec("int_b", domain.StateSubmitted, 3*time.Minute)}}
	r, _, _, p := fixture(t, st)
	p.refreshErr = errors.New("rail down")
	rep := r.RunOnce(ctx)
	if rep.Errors != 2 || len(p.refreshed) != 2 || len(st.checked) != 2 {
		t.Fatalf("report %+v, refreshed %v, pending_check %v", rep, p.refreshed, st.checked)
	}
}

func TestWithoutARailOnlyDecisionsAndBudgetsRun(t *testing.T) {
	st := &fakeStore{recs: []intents.Record{rec("int_auth", domain.StateAuthorised, time.Minute)}}
	r, _, _, _ := fixture(t, st)
	r.Payments = nil
	if rep := r.RunOnce(ctx); rep.Submitted != 0 || rep.Errors != 0 || rep.BudgetsChecked != 1 {
		t.Fatalf("report %+v", rep)
	}
}

func TestBudgetCheck(t *testing.T) {
	st := &fakeStore{money: []MoneyRow{
		{IntentID: "int_paid", Amount: 300, State: domain.StateSettled},
		{IntentID: "int_wait", Amount: 200, State: domain.StatePendingApproval, UpdatedAt: now},
	}}
	r, b, _, _ := fixture(t, st)

	// Redis empty, Postgres says 300 spent and 200 held: rebuild.
	if rebuilt, err := r.CheckBudget(ctx, "man_1"); err != nil || !rebuilt {
		t.Fatalf("rebuilt %v err %v", rebuilt, err)
	}
	if s, h, _ := b.State(ctx, "man_1"); s != 300 || h != 200 {
		t.Fatalf("state %d %d", s, h)
	}
	// Now they agree: nothing to do.
	if rebuilt, _ := r.CheckBudget(ctx, "man_1"); rebuilt {
		t.Fatal("rebuilt a correct budget")
	}
	// A payment being decided holds money Postgres can't show yet: still fine.
	b.Reserve(ctx, budget.Hold{AgentID: "agt_1", IdempotencyKey: "k", MandateID: "man_1", IntentID: "int_new", Amount: 50, Cap: 1000})
	st.money = append(st.money, MoneyRow{IntentID: "int_new", Amount: 50, State: domain.StateReceived})
	if rebuilt, _ := r.CheckBudget(ctx, "man_1"); rebuilt {
		t.Fatal("an in-flight hold counted as drift")
	}
	// More held than any payment explains (a hold from before the snapshot
	// whose payment Postgres no longer counts): rebuild, keeping the in-flight hold.
	b.Now = func() time.Time { return now.Add(-time.Second) }
	b.Reserve(ctx, budget.Hold{AgentID: "agt_1", IdempotencyKey: "k2", MandateID: "man_1", IntentID: "int_ghost", Amount: 70, Cap: 1000})
	b.Now = func() time.Time { return now }
	if rebuilt, _ := r.CheckBudget(ctx, "man_1"); !rebuilt {
		t.Fatal("a ghost hold went unnoticed")
	}
	if s, h, _ := b.State(ctx, "man_1"); s != 300 || h != 250 {
		t.Fatalf("after ghost: %d %d", s, h)
	}
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
