package sim

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// settledPayment returns a successful ₹450 payment from user@piegen.
func settledPayment(t *testing.T, s *Sim, ref string) Txn {
	t.Helper()
	txn, _, err := s.Pay(req(ref, 45000))
	if err != nil {
		t.Fatal(err)
	}
	got, ok := s.WaitSettled(txn.ID, time.Second)
	if !ok || got.Status != StatusSuccess {
		t.Fatalf("payment did not settle: %+v", got)
	}
	return got
}

func TestFullRefundCreditsThePayer(t *testing.T) {
	s := newTestSim(t, nil)
	txn := settledPayment(t, s, "p1")
	before, _ := s.Balance("user@piegen")

	rf, created, err := s.Refund(RefundRequest{ClientRef: "r1", TxnID: txn.ID, AmountPaise: 45000, Reason: "undo"})
	if err != nil || !created || rf.Status != StatusPending {
		t.Fatalf("Refund = %+v, %v, %v", rf, created, err)
	}
	done, ok := s.WaitRefund(rf.ID, time.Second)
	if !ok || done.Status != StatusSuccess || len(done.BankReference) != 12 {
		t.Fatalf("refund = %+v", done)
	}

	after, _ := s.Balance("user@piegen")
	if after-before != 45000 {
		t.Fatalf("credited %d, want 45000", after-before)
	}
	if got, _ := s.Txn(txn.ID); got.RefundedPaise != 45000 {
		t.Fatalf("txn shows %d refunded", got.RefundedPaise)
	}
}

func TestPartialRefundsCannotExceedThePayment(t *testing.T) {
	s := newTestSim(t, nil)
	txn := settledPayment(t, s, "p1")

	a, _, err := s.Refund(RefundRequest{ClientRef: "a", TxnID: txn.ID, AmountPaise: 20000})
	if err != nil {
		t.Fatal(err)
	}
	// Still pending, but already counts against what is left.
	if _, _, err := s.Refund(RefundRequest{ClientRef: "b", TxnID: txn.ID, AmountPaise: 25001}); !hasCode(err, CodeRefundTooLarge) {
		t.Fatalf("over-refund while the first is pending: %v", err)
	}
	b, _, err := s.Refund(RefundRequest{ClientRef: "b", TxnID: txn.ID, AmountPaise: 25000})
	if err != nil {
		t.Fatal(err)
	}
	s.WaitRefund(a.ID, time.Second)
	s.WaitRefund(b.ID, time.Second)

	if _, _, err := s.Refund(RefundRequest{ClientRef: "c", TxnID: txn.ID, AmountPaise: 1}); !hasCode(err, CodeRefundTooLarge) {
		t.Fatalf("refund after the full amount: %v", err)
	}
	if got, _ := s.Txn(txn.ID); got.RefundedPaise != 45000 {
		t.Fatalf("refunded %d, want 45000", got.RefundedPaise)
	}
}

// Many concurrent partial refunds: the total never passes the payment.
func TestConcurrentRefundsNeverOverRefund(t *testing.T) {
	s := newTestSim(t, nil)
	txn := settledPayment(t, s, "p1")

	var wg sync.WaitGroup
	var mu sync.Mutex
	accepted := int64(0)
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rf, _, err := s.Refund(RefundRequest{ClientRef: string(rune('A' + i)), TxnID: txn.ID, AmountPaise: 2000})
			if err == nil {
				mu.Lock()
				accepted += rf.AmountPaise
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if accepted != 44000 { // 22 x ₹20 fit into ₹450; the 23rd would pass it
		t.Fatalf("accepted %d paise of refunds, want 44000", accepted)
	}
}

func TestRefundIsIdempotentAndRejectsBadRequests(t *testing.T) {
	s := newTestSim(t, nil)
	txn := settledPayment(t, s, "p1")

	first, _, _ := s.Refund(RefundRequest{ClientRef: "same", TxnID: txn.ID, AmountPaise: 100})
	again, created, err := s.Refund(RefundRequest{ClientRef: "same", TxnID: txn.ID, AmountPaise: 9999})
	if err != nil || created || again.ID != first.ID || again.AmountPaise != 100 {
		t.Fatalf("repeat ref must return the first refund: %+v %v", again, err)
	}

	_ = s.SetBalance("poor@piegen", 0)
	failed, _, _ := s.Pay(PayRequest{ClientRef: "f", PayerVPA: "poor@piegen", PayeeVPA: "grocer@okaxis", AmountPaise: 100})
	s.WaitSettled(failed.ID, time.Second)

	// A payment that stays PENDING for the whole test, whatever the machine's speed.
	slow := New(Options{SettleDelay: time.Hour})
	slow.Seed()
	defer slow.Close()
	pending, _, _ := slow.Pay(req("slow", 100))
	if _, _, err := slow.Refund(RefundRequest{ClientRef: "x", TxnID: pending.ID, AmountPaise: 1}); !hasCode(err, CodeTxnNotSettled) {
		t.Fatalf("refund of a pending payment: %v", err)
	}

	tests := []struct {
		name string
		r    RefundRequest
		code string
	}{
		{"unknown payment", RefundRequest{ClientRef: "x", TxnID: "txn_nope", AmountPaise: 1}, CodeTxnNotFound},
		{"failed payment", RefundRequest{ClientRef: "x", TxnID: failed.ID, AmountPaise: 1}, CodeTxnNotSettled},
		{"zero amount", RefundRequest{ClientRef: "x", TxnID: txn.ID}, CodeInvalidAmount},
		{"no ref", RefundRequest{TxnID: txn.ID, AmountPaise: 1}, CodeMissingRef},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, _, err := s.Refund(tt.r); !hasCode(err, tt.code) {
				t.Fatalf("err = %v, want %s", err, tt.code)
			}
		})
	}
}

// Task 10's done-criterion: a refund webhook arrives for a settled payment.
func TestRefundWebhookArrives(t *testing.T) {
	rc := &receiver{secret: []byte("whsec_test")}
	srv := httptest.NewServer(rc)
	defer srv.Close()
	sender := &WebhookSender{URL: srv.URL, Secret: rc.secret, BaseBackoff: time.Millisecond}
	s := newTestSim(t, sender)

	txn := settledPayment(t, s, "p1")
	rf, _, err := s.Refund(RefundRequest{ClientRef: "r1", TxnID: txn.ID, AmountPaise: 15000, Reason: "user pressed undo"})
	if err != nil {
		t.Fatal(err)
	}
	s.WaitRefund(rf.ID, time.Second)
	sender.Close()

	var got *Refund
	for _, ev := range rc.events() {
		if ev.Type == "refund.succeeded" {
			var r Refund
			if err := json.Unmarshal(ev.Data, &r); err != nil {
				t.Fatal(err)
			}
			got = &r
		}
	}
	if got == nil || got.ID != rf.ID || got.TxnID != txn.ID || got.AmountPaise != 15000 || got.Status != StatusSuccess {
		t.Fatalf("refund webhook = %+v", got)
	}
}

func TestRefundOverHTTP(t *testing.T) {
	s := newTestSim(t, nil)
	h := s.Handler()
	txn := settledPayment(t, s, "p1")

	body := `{"client_ref":"r1","txn_id":"` + txn.ID + `","amount_paise":5000,"reason":"partial"}`
	rec, out := do(t, h, http.MethodPost, "/refund", body)
	if rec.Code != http.StatusAccepted || out["status"] != "PENDING" {
		t.Fatalf("create: %d %v", rec.Code, out)
	}
	id := out["id"].(string)
	s.WaitRefund(id, time.Second)

	rec, out = do(t, h, http.MethodGet, "/refund/"+id, "")
	if rec.Code != http.StatusOK || out["status"] != "SUCCESS" {
		t.Fatalf("fetch: %d %v", rec.Code, out)
	}
	rec, out = do(t, h, http.MethodPost, "/refund", `{"client_ref":"r2","txn_id":"`+txn.ID+`","amount_paise":999999}`)
	if rec.Code != http.StatusUnprocessableEntity || out["code"] != CodeRefundTooLarge {
		t.Fatalf("over-refund: %d %v", rec.Code, out)
	}
	if rec, _ := do(t, h, http.MethodGet, "/refund/rfd_nope", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown refund: %d", rec.Code)
	}
}

func hasCode(err error, code string) bool {
	e, ok := AsError(err)
	return ok && e.Code == code
}

func TestRefundFailFaultLeavesThePayerUncredited(t *testing.T) {
	rc := &receiver{secret: []byte("whsec_test")}
	srv := httptest.NewServer(rc)
	defer srv.Close()
	sender := &WebhookSender{URL: srv.URL, Secret: rc.secret, BaseBackoff: time.Millisecond}
	s := newTestSim(t, sender)

	txn := settledPayment(t, s, "p1")
	if err := s.SetFault(txn.PayeeVPA, Fault{RefundFailWith: "REFUND_DECLINED"}); err != nil {
		t.Fatal(err)
	}
	before, _ := s.Balance("user@piegen")
	rf, _, err := s.Refund(RefundRequest{ClientRef: "r1", TxnID: txn.ID, AmountPaise: 45000})
	if err != nil {
		t.Fatal(err)
	}
	done, _ := s.WaitRefund(rf.ID, time.Second)
	if done.Status != StatusFailure || done.FailureCode != "REFUND_DECLINED" || done.BankReference != "" {
		t.Fatalf("refund = %+v", done)
	}
	if after, _ := s.Balance("user@piegen"); after != before {
		t.Fatalf("payer credited %d by a failed refund", after-before)
	}
	sender.Close()
	failed := 0
	for _, ev := range rc.events() {
		if ev.Type == "refund.failed" {
			failed++
		}
	}
	if failed != 1 {
		t.Fatalf("%d refund.failed events", failed)
	}

	// A failed refund doesn't count toward the limit: a new one may follow.
	s.ClearFault(txn.PayeeVPA)
	again, _, err := s.Refund(RefundRequest{ClientRef: "r2", TxnID: txn.ID, AmountPaise: 45000})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := s.WaitRefund(again.ID, time.Second); got.Status != StatusSuccess {
		t.Fatalf("second refund = %+v", got)
	}

	if err := (Fault{RefundFailWith: "lower"}).validate(); !hasCode(err, CodeInvalidFault) {
		t.Fatalf("bad refund_fail_with accepted: %v", err)
	}
}
