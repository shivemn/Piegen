package sim

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// Task 12's done-criterion: each fault can be switched on per payee.

func TestSettleDelayFault(t *testing.T) {
	s := newTestSim(t, nil)
	if err := s.SetFault("dairy@ybl", Fault{SettleDelayMS: 300}); err != nil {
		t.Fatal(err)
	}
	slow, _, _ := s.Pay(PayRequest{ClientRef: "slow", PayerVPA: "user@piegen", PayeeVPA: "dairy@ybl", AmountPaise: 100})
	fast, _, _ := s.Pay(req("fast", 100)) // grocer@okaxis: no fault

	if _, ok := s.WaitSettled(fast.ID, time.Second); !ok {
		t.Fatal("the payee without a fault should settle normally")
	}
	if got, _ := s.Txn(slow.ID); got.Status != StatusPending {
		t.Fatalf("the delayed payee settled too early: %+v", got)
	}
	if got, ok := s.WaitSettled(slow.ID, 2*time.Second); !ok || got.Status != StatusSuccess {
		t.Fatalf("delayed payment never settled: %+v", got)
	}
}

func TestLateFailureFault(t *testing.T) {
	s := newTestSim(t, nil)
	before, _ := s.Balance("user@piegen")
	_ = s.SetFault("grocer@okaxis", Fault{FailWith: "BANK_DECLINED"})

	txn, _, err := s.Pay(req("p1", 45000))
	if err != nil || txn.Status != StatusPending {
		t.Fatalf("the payment must be accepted first: %+v %v", txn, err)
	}
	got, _ := s.WaitSettled(txn.ID, time.Second)
	if got.Status != StatusFailure || got.FailureCode != "BANK_DECLINED" {
		t.Fatalf("got %+v", got)
	}
	if after, _ := s.Balance("user@piegen"); after != before {
		t.Fatal("a failed payment must not debit")
	}
}

func TestLateFailureGivesTheBlockItsHoldBack(t *testing.T) {
	s, c := newClockSim(t)
	b := block(t, s, c, "weekly")
	_ = s.SetFault("grocer@okaxis", Fault{FailWith: "BANK_DECLINED"})

	txn, err := payFrom(s, b.ID, "p1", "grocer@okaxis", 40000)
	if err != nil {
		t.Fatal(err)
	}
	s.WaitSettled(txn.ID, time.Second)
	got, _ := s.Mandate(b.ID)
	if got.PendingPaise != 0 || got.DebitedPaise != 0 || got.RemainingPaise() != 100000 {
		t.Fatalf("block after a failed debit: %+v", got)
	}
}

func TestDuplicateWebhookFault(t *testing.T) {
	rc := &receiver{secret: []byte("whsec_test")}
	srv := httptest.NewServer(rc)
	defer srv.Close()
	sender := &WebhookSender{URL: srv.URL, Secret: rc.secret, BaseBackoff: time.Millisecond}
	s := newTestSim(t, sender)
	_ = s.SetFault("dairy@ybl", Fault{DuplicateWebhooks: true})

	dup, _, _ := s.Pay(PayRequest{ClientRef: "d", PayerVPA: "user@piegen", PayeeVPA: "dairy@ybl", AmountPaise: 100})
	once, _, _ := s.Pay(req("o", 100))
	s.WaitSettled(dup.ID, time.Second)
	s.WaitSettled(once.ID, time.Second)
	sender.Close()

	byTxn := map[string][]string{} // txn id -> event ids received
	for _, ev := range rc.events() {
		var txn Txn
		_ = json.Unmarshal(ev.Data, &txn)
		byTxn[txn.ID] = append(byTxn[txn.ID], ev.ID)
	}
	if ids := byTxn[dup.ID]; len(ids) != 2 || ids[0] != ids[1] {
		t.Fatalf("duplicated payee: got events %v, want the same ID twice", ids)
	}
	if ids := byTxn[once.ID]; len(ids) != 1 {
		t.Fatalf("normal payee: got %d events, want 1", len(ids))
	}
}

func TestResponseDelayFaultStillCreatesThePayment(t *testing.T) {
	// Use a virtual clock and deliver directly to the HTTP handler. A real
	// socket can time out before delivery, which is a different case.
	synctest.Test(t, func(t *testing.T) {
		s := newTestSim(t, nil)
		_ = s.SetFault("grocer@okaxis", Fault{ResponseDelayMS: 2000})

		// The client gives up after 100 ms, as the gateway's rail client will.
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		body := `{"client_ref":"timeout-1","payer_vpa":"user@piegen","payee_vpa":"grocer@okaxis","amount_paise":100}`
		r, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://sim.test/pay", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		start := time.Now()
		s.Handler().ServeHTTP(w, r)
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) || w.Body.Len() != 0 || time.Since(start) != 100*time.Millisecond {
			t.Fatalf("want cancellation before response after 100ms, got err=%v response=%q elapsed=%s", ctx.Err(), w.Body.String(), time.Since(start))
		}

		// ...but the payment exists, and asking again with the same ref finds it.
		_ = s.SetFault("grocer@okaxis", Fault{})
		txn, created, err := s.Pay(req("timeout-1", 100))
		if err != nil || created {
			t.Fatalf("the timed-out payment should already exist: %+v created=%v %v", txn, created, err)
		}
	})
}

func TestFaultValidationAndClearing(t *testing.T) {
	s := newTestSim(t, nil)
	bad := map[string]Fault{
		"negative delay":   {SettleDelayMS: -1},
		"delay too long":   {ResponseDelayMS: MaxFaultDelayMS + 1},
		"lower-case code":  {FailWith: "declined"},
		"code with spaces": {FailWith: "BANK DECLINED"},
	}
	for name, f := range bad {
		if err := s.SetFault("grocer@okaxis", f); !hasCode(err, CodeInvalidFault) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := s.SetFault("nobody@ybl", Fault{FailWith: "X_Y"}); !hasCode(err, CodeUnknownPayee) {
		t.Errorf("unknown payee: %v", err)
	}

	_ = s.SetFault("grocer@okaxis", Fault{FailWith: "BANK_DECLINED"})
	_ = s.SetFault("dairy@ybl", Fault{DuplicateWebhooks: true})
	if got := s.Faults(); len(got) != 2 || got[0].Payee != "dairy@ybl" {
		t.Fatalf("Faults() = %+v", got)
	}
	_ = s.SetFault("dairy@ybl", Fault{}) // an empty fault clears it
	s.ClearFault("grocer@okaxis")
	if got := s.Faults(); len(got) != 0 {
		t.Fatalf("faults left: %+v", got)
	}
}

func TestAdminAPI(t *testing.T) {
	// Switched off unless a token is configured.
	off := newTestSim(t, nil).Handler()
	if rec, _ := do(t, off, http.MethodGet, "/admin/faults", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("admin without a token configured: %d", rec.Code)
	}

	s := New(Options{SettleDelay: 5 * time.Millisecond, AdminToken: "test-admin-token-1234"})
	s.Seed()
	t.Cleanup(s.Close)
	h := s.Handler()

	call := func(method, path, body, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}

	if rec := call(http.MethodPut, "/admin/faults/grocer@okaxis", `{"fail_with":"BANK_DECLINED"}`, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", rec.Code)
	}
	if rec := call(http.MethodPut, "/admin/faults/grocer@okaxis", `{"fail_with":"BANK_DECLINED"}`, "wrong-token-000000"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token: %d", rec.Code)
	}
	if rec := call(http.MethodPut, "/admin/faults/grocer@okaxis", `{"fail_with":"BANK_DECLINED","settle_delay_ms":50}`, "test-admin-token-1234"); rec.Code != http.StatusOK {
		t.Fatalf("set fault: %d %s", rec.Code, rec.Body)
	}
	if f := s.FaultFor("grocer@okaxis"); f.FailWith != "BANK_DECLINED" || f.SettleDelayMS != 50 {
		t.Fatalf("fault not stored: %+v", f)
	}
	if rec := call(http.MethodPut, "/admin/faults/grocer@okaxis", `{"fail_with":"nope"}`, "test-admin-token-1234"); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid fault: %d", rec.Code)
	}
	rec := call(http.MethodGet, "/admin/faults", "", "test-admin-token-1234")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"payee":"grocer@okaxis"`) {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	if rec := call(http.MethodDelete, "/admin/faults/grocer@okaxis", "", "test-admin-token-1234"); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d", rec.Code)
	}
	if f := s.FaultFor("grocer@okaxis"); f != (Fault{}) {
		t.Fatalf("fault not cleared: %+v", f)
	}
}
