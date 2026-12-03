package sim

import (
	"sync"
	"testing"
	"time"
)

func newTestSim(t *testing.T, n Notifier) *Sim {
	t.Helper()
	s := New(Options{SettleDelay: 5 * time.Millisecond, Notifier: n})
	s.Seed()
	t.Cleanup(s.Close)
	return s
}

func req(ref string, amount int64) PayRequest {
	return PayRequest{ClientRef: ref, PayerVPA: "user@piegen", PayeeVPA: "grocer@okaxis", AmountPaise: amount, Note: "weekly shop"}
}

func TestPaySettlesAndDebits(t *testing.T) {
	s := newTestSim(t, nil)
	before, _ := s.Balance("user@piegen")

	txn, created, err := s.Pay(req("ref-1", 45000))
	if err != nil || !created || txn.Status != StatusPending {
		t.Fatalf("Pay = %+v, %v, %v", txn, created, err)
	}

	got, ok := s.WaitSettled(txn.ID, time.Second)
	if !ok || got.Status != StatusSuccess || len(got.BankReference) != 12 {
		t.Fatalf("settled = %+v, %v", got, ok)
	}
	after, _ := s.Balance("user@piegen")
	if before-after != 45000 {
		t.Fatalf("debited %d, want 45000", before-after)
	}
}

func TestPayIsIdempotentPerClientRef(t *testing.T) {
	s := newTestSim(t, nil)
	first, created, _ := s.Pay(req("same", 1000))
	second, createdAgain, err := s.Pay(req("same", 999999)) // different amount, same ref
	if err != nil || !created || createdAgain || first.ID != second.ID || second.AmountPaise != 1000 {
		t.Fatalf("repeat ref must return the first txn: %+v %+v %v", first, second, err)
	}
}

// Fifty concurrent retries of the same request create exactly one payment.
func TestConcurrentRetriesCreateOnePayment(t *testing.T) {
	s := newTestSim(t, nil)
	var wg sync.WaitGroup
	ids := make(chan string, 50)
	createdCount := make(chan bool, 50)
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			txn, created, err := s.Pay(req("retry", 1000))
			if err != nil {
				t.Error(err)
				return
			}
			ids <- txn.ID
			createdCount <- created
		}()
	}
	wg.Wait()
	close(ids)
	close(createdCount)

	unique := map[string]bool{}
	for id := range ids {
		unique[id] = true
	}
	n := 0
	for c := range createdCount {
		if c {
			n++
		}
	}
	if len(unique) != 1 || n != 1 {
		t.Fatalf("got %d txns and %d creations, want 1 and 1", len(unique), n)
	}
}

func TestPayRejections(t *testing.T) {
	s := newTestSim(t, nil)
	tests := []struct {
		name string
		r    PayRequest
		code string
	}{
		{"no ref", PayRequest{PayerVPA: "user@piegen", PayeeVPA: "grocer@okaxis", AmountPaise: 1}, CodeMissingRef},
		{"bad payee VPA", PayRequest{ClientRef: "a", PayerVPA: "user@piegen", PayeeVPA: "grocer", AmountPaise: 1}, CodeInvalidVPA},
		{"zero amount", PayRequest{ClientRef: "a", PayerVPA: "user@piegen", PayeeVPA: "grocer@okaxis"}, CodeInvalidAmount},
		{"over limit", PayRequest{ClientRef: "a", PayerVPA: "user@piegen", PayeeVPA: "grocer@okaxis", AmountPaise: MaxTxnPaise + 1}, CodeLimitExceeded},
		{"unknown payer", PayRequest{ClientRef: "a", PayerVPA: "nobody@piegen", PayeeVPA: "grocer@okaxis", AmountPaise: 1}, CodeUnknownPayer},
		{"unknown payee", PayRequest{ClientRef: "a", PayerVPA: "user@piegen", PayeeVPA: "refund@scam", AmountPaise: 1}, CodeUnknownPayee},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := s.Pay(tt.r)
			e, ok := AsError(err)
			if !ok || e.Code != tt.code {
				t.Fatalf("err = %v, want code %s", err, tt.code)
			}
		})
	}
}

func TestInsufficientFundsFailsAtSettlement(t *testing.T) {
	s := newTestSim(t, nil)
	_ = s.SetBalance("user@piegen", 500)

	txn, _, err := s.Pay(req("big", 1000))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := s.WaitSettled(txn.ID, time.Second)
	if got.Status != StatusFailure || got.FailureCode != CodeInsufficientFunds || got.BankReference != "" {
		t.Fatalf("got %+v", got)
	}
	if b, _ := s.Balance("user@piegen"); b != 500 {
		t.Fatalf("a failed payment must not debit; balance %d", b)
	}
}

type recorder struct {
	mu   sync.Mutex
	txns []Txn
}

func (r *recorder) TxnSettled(t Txn, _ int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.txns = append(r.txns, t)
}

func (r *recorder) RefundSettled(Refund, int) {}

func TestNotifierHearsEverySettlement(t *testing.T) {
	rec := &recorder{}
	s := newTestSim(t, rec)
	a, _, _ := s.Pay(req("a", 100))
	b, _, _ := s.Pay(req("b", 200))
	s.WaitSettled(a.ID, time.Second)
	s.WaitSettled(b.ID, time.Second)

	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.txns) != 2 {
		t.Fatalf("notified %d times, want 2", len(rec.txns))
	}
}
