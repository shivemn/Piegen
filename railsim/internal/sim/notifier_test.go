package sim

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shivemn/piegen/railsim/webhook"
)

// receiver is a test webhook endpoint that verifies every signature,
// the same way the gateway will.
type receiver struct {
	secret   []byte
	failNext atomic.Int32 // answer 500 this many times first
	mu       sync.Mutex
	got      []Event
	rejected int
}

func (rc *receiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if err := webhook.Verify(rc.secret, r.Header.Get(webhook.Header), body, time.Now(), webhook.DefaultTolerance); err != nil {
		rc.mu.Lock()
		rc.rejected++
		rc.mu.Unlock()
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if rc.failNext.Load() > 0 {
		rc.failNext.Add(-1)
		http.Error(w, "busy", http.StatusInternalServerError)
		return
	}
	var ev Event
	if err := json.Unmarshal(body, &ev); err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	rc.mu.Lock()
	rc.got = append(rc.got, ev)
	rc.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (rc *receiver) events() []Event {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return append([]Event(nil), rc.got...)
}

func TestSettledPaymentsArriveAsSignedWebhooks(t *testing.T) {
	rc := &receiver{secret: []byte("whsec_test")}
	srv := httptest.NewServer(rc)
	defer srv.Close()

	sender := &WebhookSender{URL: srv.URL, Secret: rc.secret, BaseBackoff: time.Millisecond}
	s := newTestSim(t, sender)

	ok, _, _ := s.Pay(req("ok", 100))
	_ = s.SetBalance("poor@piegen", 0)
	bad, _, _ := s.Pay(PayRequest{ClientRef: "bad", PayerVPA: "poor@piegen", PayeeVPA: "grocer@okaxis", AmountPaise: 100})
	s.WaitSettled(ok.ID, time.Second)
	s.WaitSettled(bad.ID, time.Second)
	sender.Close()

	types := map[string]string{}
	for _, ev := range rc.events() {
		var txn Txn
		if err := json.Unmarshal(ev.Data, &txn); err != nil {
			t.Fatal(err)
		}
		types[txn.ID] = ev.Type
	}
	if types[ok.ID] != "payment.succeeded" || types[bad.ID] != "payment.failed" {
		t.Fatalf("events = %v", types)
	}
}

func TestWebhookRetriesUntilAccepted(t *testing.T) {
	rc := &receiver{secret: []byte("whsec_test")}
	rc.failNext.Store(2)
	srv := httptest.NewServer(rc)
	defer srv.Close()

	sender := &WebhookSender{URL: srv.URL, Secret: rc.secret, BaseBackoff: time.Millisecond, MaxAttempts: 5}
	if err := sender.Send(Event{ID: "evt_retry", Type: "payment.succeeded"}); err != nil {
		t.Fatalf("Send = %v", err)
	}
	if got := rc.events(); len(got) != 1 || got[0].ID != "evt_retry" {
		t.Fatalf("delivered %v", got)
	}
}

func TestWebhookGivesUpAfterMaxAttempts(t *testing.T) {
	rc := &receiver{secret: []byte("whsec_test")}
	rc.failNext.Store(100)
	srv := httptest.NewServer(rc)
	defer srv.Close()

	sender := &WebhookSender{URL: srv.URL, Secret: rc.secret, BaseBackoff: time.Millisecond, MaxAttempts: 3}
	if err := sender.Send(Event{ID: "evt_x"}); err == nil {
		t.Fatal("expected an error after 3 failed attempts")
	}
	if left := rc.failNext.Load(); left != 97 {
		t.Fatalf("made %d attempts, want 3", 100-left)
	}
}

// Task 9's done-criterion: a tampered webhook is refused by the receiver.
func TestTamperedWebhookIsRejected(t *testing.T) {
	rc := &receiver{secret: []byte("whsec_test")}
	srv := httptest.NewServer(rc)
	defer srv.Close()

	body := []byte(`{"id":"evt_1","type":"payment.succeeded","data":{"id":"txn_1","amount_paise":100}}`)
	header := webhook.Sign(rc.secret, time.Now(), body)
	tampered := bytes.Replace(body, []byte(`"amount_paise":100`), []byte(`"amount_paise":100000`), 1)

	cases := map[string]struct {
		body   []byte
		header string
	}{
		"edited body":    {tampered, header},
		"no signature":   {body, ""},
		"wrong secret":   {body, webhook.Sign([]byte("attacker"), time.Now(), body)},
		"replayed later": {body, webhook.Sign(rc.secret, time.Now().Add(-10*time.Minute), body)},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r, _ := http.NewRequest(http.MethodPost, srv.URL, bytes.NewReader(c.body))
			if c.header != "" {
				r.Header.Set(webhook.Header, c.header)
			}
			resp, err := http.DefaultClient.Do(r)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", resp.StatusCode)
			}
		})
	}
	if len(rc.events()) != 0 {
		t.Fatal("a tampered event was accepted")
	}
}

func TestCloseStopsRetryWaits(t *testing.T) {
	rc := &receiver{secret: []byte("s")}
	rc.failNext.Store(100)
	srv := httptest.NewServer(rc)
	defer srv.Close()

	sender := &WebhookSender{URL: srv.URL, Secret: rc.secret, BaseBackoff: time.Hour, MaxAttempts: 5}
	done := make(chan error, 1)
	go func() { done <- sender.Send(Event{ID: "evt_slow"}) }()
	time.Sleep(50 * time.Millisecond)
	sender.Close()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected a stopped error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not interrupt the retry wait")
	}
}
