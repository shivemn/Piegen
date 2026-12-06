package api

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/shivemn/piegen/gateway/internal/metrics"
)

// Metrics is what the API counts. A nil *Metrics counts nothing.
type Metrics struct {
	decisions *metrics.Counter
	decide    *metrics.Histogram
	requests  *metrics.Counter
	latency   *metrics.Histogram
}

// Decision latency buckets: the target is under 2 ms at p50.
var decideBuckets = []float64{0.0005, 0.001, 0.002, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 1}

// NewMetrics registers the API's metrics.
func NewMetrics(r *metrics.Registry) *Metrics {
	return &Metrics{
		decisions: r.NewCounter("piegen_decisions_total", "Payment decisions, by verdict.", "verdict"),
		decide: r.NewHistogram("piegen_decision_seconds",
			"Time from a payment request being recorded to its verdict (policy, risk, budget hold).", decideBuckets, "verdict"),
		requests: r.NewCounter("piegen_http_requests_total", "HTTP requests, by route and status code.", "route", "code"),
		latency: r.NewHistogram("piegen_http_request_seconds", "HTTP request duration, by route.",
			[]float64{0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5}, "route"),
	}
}

func (m *Metrics) decided(verdict string, d time.Duration) {
	if m == nil {
		return
	}
	m.decisions.Inc(verdict)
	m.decide.Observe(d.Seconds(), verdict)
}

// Middleware counts requests by the route the ServeMux matched. The event
// stream is counted but not timed: it stays open for as long as it's read.
func (m *Metrics) Middleware(next http.Handler) http.Handler {
	if m == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t0 := time.Now()
		rw := &codeWriter{ResponseWriter: w, code: http.StatusOK}
		next.ServeHTTP(rw, r)
		route := r.Pattern
		if route == "" || strings.HasSuffix(route, "/") {
			route = "other" // unmatched paths: don't let scanners mint series
		}
		m.requests.Inc(route, strconv.Itoa(rw.code))
		if !strings.HasSuffix(route, "/v1/stream") {
			m.latency.Since(t0, route)
		}
	})
}

type codeWriter struct {
	http.ResponseWriter
	code  int
	wrote bool
}

func (w *codeWriter) WriteHeader(code int) {
	if !w.wrote {
		w.code, w.wrote = code, true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *codeWriter) Write(b []byte) (int, error) {
	w.wrote = true
	return w.ResponseWriter.Write(b)
}

func (w *codeWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *codeWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
