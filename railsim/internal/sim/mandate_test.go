package sim

import (
	"net/http"
	"sync"
	"testing"
	"time"
)

// clock is a settable time source for expiry tests.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newClockSim(t *testing.T) (*Sim, *clock) {
	t.Helper()
	c := &clock{t: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)}
	s := New(Options{SettleDelay: 5 * time.Millisecond, Now: c.Now})
	s.Seed()
	t.Cleanup(s.Close)
	return s, c
}

// block makes a ₹1,000 block for user@piegen, valid for a week.
func block(t *testing.T, s *Sim, c *clock, ref string, payees ...string) Block {
	t.Helper()
	b, created, err := s.CreateMandate(MandateRequest{
		ClientRef: ref, PayerVPA: "user@piegen", PayeeVPAs: payees,
		AmountPaise: 100000, ValidUntil: c.Now().Add(7 * 24 * time.Hour),
	})
	if err != nil || !created {
		t.Fatalf("CreateMandate = %+v, %v, %v", b, created, err)
	}
	return b
}

func payFrom(s *Sim, mandateID, ref, payee string, amount int64) (Txn, error) {
	txn, _, err := s.Pay(PayRequest{ClientRef: ref, PayerVPA: "user@piegen", PayeeVPA: payee, MandateID: mandateID, AmountPaise: amount})
	return txn, err
}

// Task 11's done-criterion: debits beyond the block fail.
func TestDebitsBeyondTheBlockFail(t *testing.T) {
	s, c := newClockSim(t)
	before, _ := s.Balance("user@piegen")
	b := block(t, s, c, "weekly")

	if after, _ := s.Balance("user@piegen"); before-after != 100000 {
		t.Fatalf("blocking should set aside ₹1,000; balance moved by %d", before-after)
	}

	first, err := payFrom(s, b.ID, "p1", "grocer@okaxis", 60000)
	if err != nil {
		t.Fatal(err)
	}
	// ₹400 left, even before the first debit settles.
	if _, err := payFrom(s, b.ID, "p2", "dairy@ybl", 40001); !hasCode(err, CodeMandateExceeded) {
		t.Fatalf("debit past the block while one is pending: %v", err)
	}
	second, err := payFrom(s, b.ID, "p3", "dairy@ybl", 40000)
	if err != nil {
		t.Fatal(err)
	}
	s.WaitSettled(first.ID, time.Second)
	s.WaitSettled(second.ID, time.Second)

	if _, err := payFrom(s, b.ID, "p4", "grocer@okaxis", 1); !hasCode(err, CodeMandateExceeded) {
		t.Fatalf("debit from an empty block: %v", err)
	}
	got, _ := s.Mandate(b.ID)
	if got.DebitedPaise != 100000 || got.PendingPaise != 0 || got.RemainingPaise() != 0 {
		t.Fatalf("block = %+v", got)
	}
	// The rest of the balance was never touched by the debits.
	if after, _ := s.Balance("user@piegen"); before-after != 100000 {
		t.Fatalf("balance moved by %d, want exactly the ₹1,000 block", before-after)
	}
}

func TestBlockedFundsAreSpendableEvenWithAnEmptyBalance(t *testing.T) {
	s, c := newClockSim(t)
	_ = s.SetBalance("user@piegen", 100000)
	b := block(t, s, c, "all-in")
	if bal, _ := s.Balance("user@piegen"); bal != 0 {
		t.Fatalf("balance = %d, want 0 after blocking all of it", bal)
	}

	txn, err := payFrom(s, b.ID, "p1", "grocer@okaxis", 30000)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := s.WaitSettled(txn.ID, time.Second); got.Status != StatusSuccess {
		t.Fatalf("a debit from blocked funds must not bounce: %+v", got)
	}
	// A normal payment, outside the block, still has nothing to draw on.
	normal, _, _ := s.Pay(req("normal", 100))
	if got, _ := s.WaitSettled(normal.ID, time.Second); got.FailureCode != CodeInsufficientFunds {
		t.Fatalf("payment outside the block: %+v", got)
	}
}

func TestMandateRules(t *testing.T) {
	s, c := newClockSim(t)
	b := block(t, s, c, "groceries-only", "grocer@okaxis", "dairy@ybl")

	if _, err := payFrom(s, b.ID, "x1", "gadgets@okicici", 100); !hasCode(err, CodePayeeNotInMandate) {
		t.Fatalf("payee outside the mandate: %v", err)
	}
	if _, err := payFrom(s, "mdt_nope", "x2", "grocer@okaxis", 100); !hasCode(err, CodeMandateNotFound) {
		t.Fatalf("unknown mandate: %v", err)
	}
	_ = s.SetBalance("other@piegen", 100000)
	if _, _, err := s.Pay(PayRequest{ClientRef: "x3", PayerVPA: "other@piegen", PayeeVPA: "grocer@okaxis", MandateID: b.ID, AmountPaise: 100}); !hasCode(err, CodeMandatePayer) {
		t.Fatalf("someone else's mandate: %v", err)
	}
	if got, _ := s.Mandate(b.ID); got.PendingPaise != 0 {
		t.Fatalf("refused debits must not hold money: %+v", got)
	}
}

func TestRevokeReleasesWhatIsLeft(t *testing.T) {
	s, c := newClockSim(t)
	b := block(t, s, c, "weekly")
	afterBlock, _ := s.Balance("user@piegen")

	inFlight, err := payFrom(s, b.ID, "p1", "grocer@okaxis", 30000)
	if err != nil {
		t.Fatal(err)
	}
	revoked, err := s.RevokeMandate(b.ID) // while p1 is still pending
	if err != nil || revoked.Status != BlockRevoked || revoked.ReleasedPaise != 70000 {
		t.Fatalf("revoke = %+v, %v", revoked, err)
	}
	if bal, _ := s.Balance("user@piegen"); bal-afterBlock != 70000 {
		t.Fatalf("released %d to the balance, want 70000", bal-afterBlock)
	}

	// The debit that was already in flight still settles against the block.
	if got, _ := s.WaitSettled(inFlight.ID, time.Second); got.Status != StatusSuccess {
		t.Fatalf("in-flight debit: %+v", got)
	}
	if _, err := payFrom(s, b.ID, "p2", "grocer@okaxis", 100); !hasCode(err, CodeMandateInactive) {
		t.Fatalf("debit after revoke: %v", err)
	}
	if again, _ := s.RevokeMandate(b.ID); again.ReleasedPaise != 70000 {
		t.Fatalf("revoking twice must not release twice: %+v", again)
	}
}

func TestBlockExpires(t *testing.T) {
	s, c := newClockSim(t)
	b := block(t, s, c, "weekly")
	txn, _ := payFrom(s, b.ID, "p1", "grocer@okaxis", 25000)
	s.WaitSettled(txn.ID, time.Second)
	afterDebit, _ := s.Balance("user@piegen")

	c.Advance(7*24*time.Hour - time.Second)
	if got, _ := s.Mandate(b.ID); got.Status != BlockActive {
		t.Fatalf("expired a second early: %+v", got)
	}
	c.Advance(time.Second)
	got, _ := s.Mandate(b.ID)
	if got.Status != BlockExpired || got.ReleasedPaise != 75000 {
		t.Fatalf("after expiry: %+v", got)
	}
	if bal, _ := s.Balance("user@piegen"); bal-afterDebit != 75000 {
		t.Fatalf("expiry released %d, want 75000", bal-afterDebit)
	}
	if _, err := payFrom(s, b.ID, "p2", "grocer@okaxis", 100); !hasCode(err, CodeMandateInactive) {
		t.Fatalf("debit after expiry: %v", err)
	}
}

// Many agents paying at once from one block never take more than it holds.
func TestConcurrentDebitsStayWithinTheBlock(t *testing.T) {
	s, c := newClockSim(t)
	b := block(t, s, c, "shared")

	var wg sync.WaitGroup
	var mu sync.Mutex
	var accepted []string
	for i := range 60 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			txn, err := payFrom(s, b.ID, "c"+string(rune('A'+i)), "grocer@okaxis", 3000)
			if err == nil {
				mu.Lock()
				accepted = append(accepted, txn.ID)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	for _, id := range accepted {
		s.WaitSettled(id, time.Second)
	}
	got, _ := s.Mandate(b.ID)
	if len(accepted) != 33 || got.DebitedPaise != 99000 { // 33 x ₹30 fit in ₹1,000
		t.Fatalf("accepted %d debits, debited %d; want 33 and 99000", len(accepted), got.DebitedPaise)
	}
}

func TestCreateMandateValidation(t *testing.T) {
	s, c := newClockSim(t)
	week := c.Now().Add(7 * 24 * time.Hour)
	tests := []struct {
		name string
		r    MandateRequest
		code string
	}{
		{"no ref", MandateRequest{PayerVPA: "user@piegen", AmountPaise: 100, ValidUntil: week}, CodeMissingRef},
		{"zero amount", MandateRequest{ClientRef: "a", PayerVPA: "user@piegen", ValidUntil: week}, CodeInvalidAmount},
		{"over limit", MandateRequest{ClientRef: "a", PayerVPA: "user@piegen", AmountPaise: MaxBlockPaise + 1, ValidUntil: week}, CodeLimitExceeded},
		{"already expired", MandateRequest{ClientRef: "a", PayerVPA: "user@piegen", AmountPaise: 100, ValidUntil: c.Now()}, CodeInvalidValidity},
		{"too long", MandateRequest{ClientRef: "a", PayerVPA: "user@piegen", AmountPaise: 100, ValidUntil: c.Now().Add(91 * 24 * time.Hour)}, CodeInvalidValidity},
		{"unknown payee", MandateRequest{ClientRef: "a", PayerVPA: "user@piegen", PayeeVPAs: []string{"refund@scam"}, AmountPaise: 100, ValidUntil: week}, CodeUnknownPayee},
		{"unknown payer", MandateRequest{ClientRef: "a", PayerVPA: "nobody@piegen", AmountPaise: 100, ValidUntil: week}, CodeUnknownPayer},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, _, err := s.CreateMandate(tt.r); !hasCode(err, tt.code) {
				t.Fatalf("err = %v, want %s", err, tt.code)
			}
		})
	}

	_ = s.SetBalance("user@piegen", 500)
	if _, _, err := s.CreateMandate(MandateRequest{ClientRef: "big", PayerVPA: "user@piegen", AmountPaise: 501, ValidUntil: week}); !hasCode(err, CodeInsufficientFunds) {
		t.Fatalf("blocking more than the balance: %v", err)
	}

	_ = s.SetBalance("user@piegen", 100000)
	first, _, _ := s.CreateMandate(MandateRequest{ClientRef: "same", PayerVPA: "user@piegen", AmountPaise: 300, ValidUntil: week})
	again, created, err := s.CreateMandate(MandateRequest{ClientRef: "same", PayerVPA: "user@piegen", AmountPaise: 900, ValidUntil: week})
	if err != nil || created || again.ID != first.ID || again.BlockedPaise != 300 {
		t.Fatalf("repeat ref must return the first block: %+v %v", again, err)
	}
	if bal, _ := s.Balance("user@piegen"); bal != 100000-300 {
		t.Fatalf("a repeat must not block twice; balance %d", bal)
	}
}

func TestMandatesOverHTTP(t *testing.T) {
	s, c := newClockSim(t)
	h := s.Handler()
	until := c.Now().Add(48 * time.Hour).Format(time.RFC3339)

	rec, out := do(t, h, http.MethodPost, "/mandates",
		`{"client_ref":"m1","payer_vpa":"user@piegen","payee_vpas":["grocer@okaxis"],"amount_paise":50000,"valid_until":"`+until+`"}`)
	if rec.Code != http.StatusCreated || out["status"] != "ACTIVE" {
		t.Fatalf("create: %d %v", rec.Code, out)
	}
	id := out["id"].(string)

	rec, out = do(t, h, http.MethodPost, "/pay",
		`{"client_ref":"p1","payer_vpa":"user@piegen","payee_vpa":"grocer@okaxis","mandate_id":"`+id+`","amount_paise":60000}`)
	if rec.Code != http.StatusUnprocessableEntity || out["code"] != CodeMandateExceeded {
		t.Fatalf("over-debit: %d %v", rec.Code, out)
	}
	rec, out = do(t, h, http.MethodPost, "/pay",
		`{"client_ref":"p2","payer_vpa":"user@piegen","payee_vpa":"grocer@okaxis","mandate_id":"`+id+`","amount_paise":20000}`)
	if rec.Code != http.StatusAccepted || out["mandate_id"] != id {
		t.Fatalf("debit: %d %v", rec.Code, out)
	}
	s.WaitSettled(out["id"].(string), time.Second)

	rec, out = do(t, h, http.MethodGet, "/mandates/"+id, "")
	if rec.Code != http.StatusOK || out["debited_paise"] != float64(20000) {
		t.Fatalf("get: %d %v", rec.Code, out)
	}
	rec, out = do(t, h, http.MethodPost, "/mandates/"+id+"/revoke", "")
	if rec.Code != http.StatusOK || out["status"] != "REVOKED" || out["released_paise"] != float64(30000) {
		t.Fatalf("revoke: %d %v", rec.Code, out)
	}
	if rec, _ := do(t, h, http.MethodGet, "/mandates/mdt_nope", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown get: %d", rec.Code)
	}
	if rec, _ := do(t, h, http.MethodPost, "/mandates/mdt_nope/revoke", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown revoke: %d", rec.Code)
	}
}
