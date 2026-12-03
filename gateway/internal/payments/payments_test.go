package payments

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/shivemn/piegen/gateway/internal/budget"
	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/intents"
	"github.com/shivemn/piegen/gateway/internal/rail"
)

var ctx = context.Background()

// ---- fakes ----

type memStore struct {
	mu       sync.Mutex
	recs     map[string]intents.Record
	finishes int // ledger rows written
}

func (m *memStore) Get(_ context.Context, id string) (intents.Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.recs[id]
	if !ok {
		return intents.Record{}, intents.ErrNotFound
	}
	return r, nil
}

func (m *memStore) move(id string, from []domain.State, to domain.State, txn string, at time.Time) (intents.Record, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.recs[id]
	for _, f := range from {
		if r.State == f {
			if err := r.MoveTo(to, at); err != nil {
				return r, false, err
			}
			if r.RailTxnID == "" {
				r.RailTxnID = txn
			}
			m.recs[id] = r
			return r, true, nil
		}
	}
	return r, false, nil
}

func (m *memStore) MarkSubmitted(_ context.Context, id string, at time.Time) (intents.Record, bool, error) {
	return m.move(id, []domain.State{domain.StateAuthorised}, domain.StateSubmitted, "", at)
}

func (m *memStore) SetRailTxn(_ context.Context, id, txn string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.recs[id]
	if r.RailTxnID == "" {
		r.RailTxnID = txn
		m.recs[id] = r
	}
	return nil
}

func (m *memStore) Finish(_ context.Context, id string, to domain.State, txn string, _ []byte, at time.Time) (intents.Record, bool, error) {
	r, moved, err := m.move(id, []domain.State{domain.StateSubmitted, domain.StatePendingCheck}, to, txn, at)
	if moved {
		m.mu.Lock()
		m.finishes++
		m.mu.Unlock()
	}
	return r, moved, err
}

// fakeRail dedupes on client_ref like the simulator.
type fakeRail struct {
	mu     sync.Mutex
	byRef  map[string]rail.Txn
	down   bool
	reject string // payee to reject
	calls  int
}

func (f *fakeRail) Name() string { return "fake" }

func (f *fakeRail) Submit(_ context.Context, p rail.Payment) (rail.Txn, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.down {
		return rail.Txn{}, errors.New("connection reset")
	}
	if p.PayeeVPA == f.reject {
		return rail.Txn{}, &rail.RejectedError{Code: "INSUFFICIENT_FUNDS", Message: "no money"}
	}
	if t, ok := f.byRef[p.ClientRef]; ok {
		return t, nil
	}
	t := rail.Txn{ID: fmt.Sprintf("txn_%d", len(f.byRef)+1), ClientRef: p.ClientRef, PayeeVPA: p.PayeeVPA, Amount: p.Amount, Status: rail.Pending}
	f.byRef[p.ClientRef] = t
	return t, nil
}

func (f *fakeRail) Status(_ context.Context, id string) (rail.Txn, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range f.byRef {
		if t.ID == id {
			return t, nil
		}
	}
	return rail.Txn{}, rail.ErrNotFound
}

// settle makes the rail report a final status for a payment.
func (f *fakeRail) settle(ref string, s rail.Status) rail.Txn {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.byRef[ref]
	t.Status = s
	f.byRef[ref] = t
	return t
}

// ---- fixture ----

// An authorised ₹300 payment to dairy@ybl with its budget hold in place.
func fixture(t *testing.T) (*Service, *memStore, *fakeRail, *budget.Budgets, intents.Record) {
	t.Helper()
	rdb := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	t.Cleanup(func() { rdb.Close() })
	b := budget.New(rdb, budget.Config{})
	rec := intents.Record{MandateVersion: 1, Intent: domain.Intent{
		ID: "int_1", AgentID: "agt_1", MandateID: "man_1", IdempotencyKey: "k1", PayeeVPA: "dairy@ybl",
		Amount: domain.Rupees(300), State: domain.StateAuthorised,
	}}
	if _, err := b.Reserve(ctx, budget.Hold{AgentID: "agt_1", IdempotencyKey: "k1", MandateID: "man_1",
		IntentID: "int_1", Amount: rec.Amount, Cap: domain.Rupees(1000)}); err != nil {
		t.Fatal(err)
	}
	st := &memStore{recs: map[string]intents.Record{"int_1": rec}}
	r := &fakeRail{byRef: map[string]rail.Txn{}}
	return &Service{Rail: r, Store: st, Budget: b, PayerVPA: "user@piegen"}, st, r, b, rec
}

func budgetIs(t *testing.T, b *budget.Budgets, spent, held int64) {
	t.Helper()
	s, h, err := b.State(ctx, "man_1")
	if err != nil || s != domain.Rupees(spent) || h != domain.Rupees(held) {
		t.Fatalf("budget spent %s held %s, want ₹%d and ₹%d (%v)", s, h, spent, held, err)
	}
}

// ---- tests ----

func TestReceivedToSettled(t *testing.T) {
	svc, st, r, b, rec := fixture(t)
	got, err := svc.Submit(ctx, rec)
	if err != nil || got.State != domain.StateSubmitted || got.RailTxnID != "txn_1" {
		t.Fatalf("submit: %+v %v", got, err)
	}
	budgetIs(t, b, 0, 300)

	tx := r.settle("int_1", rail.Settled)
	for range 3 { // the simulator can deliver a webhook more than once
		if err := svc.Apply(ctx, tx); err != nil {
			t.Fatal(err)
		}
	}
	cur, _ := st.Get(ctx, "int_1")
	if cur.State != domain.StateSettled || st.finishes != 1 {
		t.Fatalf("state %s, ledger rows %d", cur.State, st.finishes)
	}
	budgetIs(t, b, 300, 0)
}

type history struct{ seen []string }

func (h *history) Observe(_ context.Context, agent, payee string, amount domain.Money) error {
	h.seen = append(h.seen, fmt.Sprint(agent, " ", payee, " ", int64(amount)))
	return nil
}

func TestSettledPaymentsTeachTheRiskHistoryOnce(t *testing.T) {
	svc, _, r, _, rec := fixture(t)
	h := &history{}
	svc.History = h
	svc.Submit(ctx, rec)
	tx := r.settle("int_1", rail.Settled)
	svc.Apply(ctx, tx)
	svc.Apply(ctx, tx) // duplicate webhook
	if len(h.seen) != 1 || h.seen[0] != "agt_1 dairy@ybl 30000" {
		t.Fatalf("history saw %v", h.seen)
	}
}

func TestRailRejectionFailsAndFreesTheHold(t *testing.T) {
	svc, st, r, b, rec := fixture(t)
	r.reject = "dairy@ybl"
	got, err := svc.Submit(ctx, rec)
	if err != nil || got.State != domain.StateFailed {
		t.Fatalf("got %s %v", got.State, err)
	}
	if st.finishes != 1 {
		t.Fatalf("ledger rows %d", st.finishes)
	}
	budgetIs(t, b, 0, 0)
}

func TestRailDownLeavesItSubmittedForTheReconciler(t *testing.T) {
	svc, _, r, b, rec := fixture(t)
	r.down = true
	got, err := svc.Submit(ctx, rec)
	if err == nil || got.State != domain.StateSubmitted || got.RailTxnID != "" {
		t.Fatalf("got %+v %v", got, err)
	}
	budgetIs(t, b, 0, 300) // still held: the money may yet move

	r.down = false
	got, err = svc.Refresh(ctx, got) // no rail id yet: submits again
	if err != nil || got.RailTxnID != "txn_1" {
		t.Fatalf("refresh: %+v %v", got, err)
	}
	got, err = svc.Refresh(ctx, got)
	if err != nil || got.State != domain.StateSubmitted {
		t.Fatalf("still pending: %s %v", got.State, err)
	}
	r.settle("int_1", rail.Settled)
	got, err = svc.Refresh(ctx, got)
	if err != nil || got.State != domain.StateSettled {
		t.Fatalf("settled: %s %v", got.State, err)
	}
	if len(r.byRef) != 1 {
		t.Fatalf("%d rail payments, want 1", len(r.byRef))
	}
	budgetIs(t, b, 300, 0)
}

func TestSubmitIsIdempotent(t *testing.T) {
	svc, _, r, _, rec := fixture(t)
	first, _ := svc.Submit(ctx, rec)
	again, err := svc.Submit(ctx, rec) // a retry that still thinks it's authorised
	if err != nil || again.RailTxnID != first.RailTxnID || len(r.byRef) != 1 {
		t.Fatalf("again %+v err %v, rail payments %d", again, err, len(r.byRef))
	}
}

func TestOnlyAuthorisedPaymentsAreSent(t *testing.T) {
	svc, st, r, _, rec := fixture(t)
	for _, s := range []domain.State{domain.StateReceived, domain.StatePendingApproval, domain.StateDenied} {
		rec.State = s
		st.recs["int_1"] = rec
		got, err := svc.Submit(ctx, rec)
		if err != nil || got.State != s || r.calls != 0 {
			t.Fatalf("%s: got %s, rail calls %d, err %v", s, got.State, r.calls, err)
		}
	}
}

func TestEventsThatDontMatchAreRefused(t *testing.T) {
	svc, st, r, b, rec := fixture(t)
	if _, err := svc.Submit(ctx, rec); err != nil {
		t.Fatal(err)
	}
	tx := r.settle("int_1", rail.Settled)

	bad := map[string]rail.Txn{}
	unknown := tx
	unknown.ClientRef = "int_nope"
	bad["unknown payment"] = unknown
	amount := tx
	amount.Amount++
	bad["different amount"] = amount
	payee := tx
	payee.PayeeVPA = "mule@ybl"
	bad["different payee"] = payee
	otherTxn := tx
	otherTxn.ID = "txn_999"
	bad["different rail transaction"] = otherTxn

	for name, x := range bad {
		if err := svc.Apply(ctx, x); !errors.Is(err, rail.ErrBadEvent) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if cur, _ := st.Get(ctx, "int_1"); cur.State != domain.StateSubmitted {
		t.Fatalf("state %s", cur.State)
	}
	budgetIs(t, b, 0, 300)
}

func TestFirstFinalAnswerStands(t *testing.T) {
	svc, st, r, b, rec := fixture(t)
	svc.Submit(ctx, rec)
	if err := svc.Apply(ctx, r.settle("int_1", rail.Settled)); err != nil {
		t.Fatal(err)
	}
	if err := svc.Apply(ctx, r.settle("int_1", rail.Failed)); err != nil {
		t.Fatal(err)
	}
	if cur, _ := st.Get(ctx, "int_1"); cur.State != domain.StateSettled || st.finishes != 1 {
		t.Fatalf("state %s, ledger rows %d", cur.State, st.finishes)
	}
	budgetIs(t, b, 300, 0)
}

func TestWebhookBeforeSubmitIsRetriedLater(t *testing.T) {
	svc, _, _, _, _ := fixture(t)
	// The rail knows the payment but the gateway hasn't marked it submitted
	// (only possible if the gateway crashed between the two).
	err := svc.Apply(ctx, rail.Txn{ID: "txn_1", ClientRef: "int_1", PayeeVPA: "dairy@ybl", Amount: domain.Rupees(300), Status: rail.Settled})
	if !errors.Is(err, rail.ErrRetryLater) {
		t.Fatalf("err %v", err)
	}
}
