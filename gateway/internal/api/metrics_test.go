package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/metrics"
)

func scrape(r *metrics.Registry) string {
	var b strings.Builder
	r.WriteTo(context.Background(), &b)
	return b.String()
}

func TestDecisionsAreCountedOnce(t *testing.T) {
	reg := &metrics.Registry{}
	dec := &fakeDecider{decisions: map[string]domain.Decision{}}
	_, agent := setupWith(t, func(d *Deps) { d.Decider = dec; d.Metrics = NewMetrics(reg) })
	pay := map[string]any{"mandate_id": "man_weekly01", "payee_vpa": "dairy@ybl", "category": "groceries",
		"amount_paise": 60000, "purpose": "milk", "idempotency_key": "order-1"}
	agent.do(http.MethodPost, "/v1/intents", pay)
	agent.do(http.MethodPost, "/v1/intents", pay) // a retry decides nothing new

	out := scrape(reg)
	for _, want := range []string{
		`piegen_decisions_total{verdict="require_approval"} 1`,
		`piegen_decision_seconds_count{verdict="require_approval"} 1`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}

func TestRequestsAreCountedByRoute(t *testing.T) {
	reg := &metrics.Registry{}
	m := NewMetrics(reg)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/intents/{id}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) })
	h := m.Middleware(mux)
	for _, p := range []string{"/v1/intents/int_1", "/v1/intents/int_2", "/wp-admin/x.php"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, p, nil))
	}
	out := scrape(reg)
	for _, want := range []string{
		`piegen_http_requests_total{route="GET /v1/intents/{id}",code="404"} 2`,
		`piegen_http_requests_total{route="other",code="404"} 1`,
		`piegen_http_request_seconds_count{route="GET /v1/intents/{id}"} 2`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "int_1") || strings.Contains(out, "wp-admin") {
		t.Errorf("raw paths leaked into labels:\n%s", out)
	}
}
