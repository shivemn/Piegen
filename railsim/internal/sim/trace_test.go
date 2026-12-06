package sim

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shivemn/piegen/railsim/internal/tracing"
)

// A traced payment's settlement and its webhook join the caller's trace.
func TestSettlementFollowsTheCallersTrace(t *testing.T) {
	var mu sync.Mutex
	var spans []map[string]any
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ResourceSpans []struct {
				ScopeSpans []struct{ Spans []map[string]any }
			}
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &req)
		mu.Lock()
		for _, rs := range req.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				spans = append(spans, ss.Spans...)
			}
		}
		mu.Unlock()
	}))
	defer collector.Close()

	var hookTrace string
	hooks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hookTrace = r.Header.Get("traceparent")
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer hooks.Close()

	tracer := tracing.New("piegen-railsim", collector.URL+"/v1/traces", tracing.WithInterval(10*time.Millisecond))
	sender := &WebhookSender{URL: hooks.URL, Secret: []byte("whsec_test"), Tracer: tracer}
	s := New(Options{SettleDelay: 20 * time.Millisecond, Notifier: sender, Tracer: tracer})
	s.Seed()
	srv := httptest.NewServer(tracer.Middleware(s.Handler()))
	defer srv.Close()

	const caller = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/pay", bytes.NewReader([]byte(
		`{"client_ref":"int_1","payer_vpa":"user@piegen","payee_vpa":"grocer@okaxis","amount_paise":16400}`)))
	req.Header.Set("traceparent", caller)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var txn Txn
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err := json.Unmarshal(raw, &txn); err != nil || txn.ID == "" {
		t.Fatalf("pay: %d %s", resp.StatusCode, raw)
	}
	if _, ok := s.WaitSettled(txn.ID, 2*time.Second); !ok {
		t.Fatal("not settled")
	}
	sender.Close()
	s.Close()
	ctx, cancel := contextWithTimeout(2 * time.Second)
	defer cancel()
	_ = tracer.Shutdown(ctx)

	mu.Lock()
	defer mu.Unlock()
	byName := map[string]map[string]any{}
	for _, sp := range spans {
		byName[sp["name"].(string)] = sp
	}
	pay, settle, hook := byName["POST /pay"], byName["settle"], byName["POST webhook payment.succeeded"]
	if pay == nil || settle == nil || hook == nil {
		t.Fatalf("spans: %v", byName)
	}
	for _, sp := range []map[string]any{pay, settle, hook} {
		if sp["traceId"] != "4bf92f3577b34da6a3ce929d0e0e4736" {
			t.Fatalf("%s left the trace: %v", sp["name"], sp["traceId"])
		}
	}
	if pay["parentSpanId"] != "00f067aa0ba902b7" || settle["parentSpanId"] != pay["spanId"] || hook["parentSpanId"] != settle["spanId"] {
		t.Fatalf("parents: pay<-%v settle<-%v hook<-%v", pay["parentSpanId"], settle["parentSpanId"], hook["parentSpanId"])
	}
	if !strings.Contains(hookTrace, hook["spanId"].(string)) {
		t.Fatalf("the webhook carried %q, not its own span %v", hookTrace, hook["spanId"])
	}
}

func contextWithTimeout(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}
