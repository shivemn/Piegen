// Package tracing follows one payment across services with OpenTelemetry's
// wire formats and no SDK: W3C Trace Context (the traceparent header)
// carries a trace between processes, and finished spans go to any OTLP/HTTP
// receiver (an OpenTelemetry Collector, Grafana Tempo, Jaeger) as OTLP JSON.
// See docs/adr/0010-tracing-without-the-sdk.md for why. This is a copy of
// gateway/internal/tracing: the two modules build separately.
//
// Spans are always created, so a trace keeps flowing through a service even
// when that service exports nothing; with no endpoint set they're dropped.
package tracing

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Kind is OTLP's span kind.
type Kind int

const (
	Internal Kind = 1
	Server   Kind = 2
	Client   Kind = 3
)

// SpanContext identifies a span within a trace.
type SpanContext struct {
	TraceID [16]byte
	SpanID  [8]byte
	Sampled bool
}

// Valid reports whether both IDs are set (all-zero IDs are invalid).
func (sc SpanContext) Valid() bool { return sc.TraceID != [16]byte{} && sc.SpanID != [8]byte{} }

// Traceparent is the W3C header value for sc.
func (sc SpanContext) Traceparent() string {
	flags := "00"
	if sc.Sampled {
		flags = "01"
	}
	return "00-" + hex.EncodeToString(sc.TraceID[:]) + "-" + hex.EncodeToString(sc.SpanID[:]) + "-" + flags
}

// TraceIDString is the trace ID in hex, as trace UIs show it.
func (sc SpanContext) TraceIDString() string { return hex.EncodeToString(sc.TraceID[:]) }

// Parse reads a traceparent header. Unknown versions are read as version 00,
// as the spec asks; anything malformed is rejected.
func Parse(h string) (SpanContext, bool) {
	var sc SpanContext
	parts := strings.Split(strings.TrimSpace(h), "-")
	if len(parts) < 4 || len(parts[0]) != 2 || parts[0] == "ff" || len(parts[1]) != 32 || len(parts[2]) != 16 || len(parts[3]) != 2 {
		return sc, false
	}
	if parts[0] == "00" && len(parts) != 4 {
		return sc, false
	}
	if _, err := hex.Decode(sc.TraceID[:], []byte(parts[1])); err != nil {
		return SpanContext{}, false
	}
	if _, err := hex.Decode(sc.SpanID[:], []byte(parts[2])); err != nil {
		return SpanContext{}, false
	}
	var flags [1]byte
	if _, err := hex.Decode(flags[:], []byte(parts[3])); err != nil {
		return SpanContext{}, false
	}
	sc.Sampled = flags[0]&1 == 1
	return sc, sc.Valid()
}

// Span is one timed operation. All methods are safe on a nil *Span.
type Span struct {
	t      *Tracer
	sc     SpanContext
	parent [8]byte
	name   string
	kind   Kind
	start  time.Time

	mu     sync.Mutex
	end    time.Time
	attrs  []attr
	status int // 0 unset, 1 ok, 2 error
	msg    string
	ended  bool
}

type attr struct {
	key string
	val any // string, int64, bool or float64
}

// Context is the span's identity.
func (s *Span) Context() SpanContext {
	if s == nil {
		return SpanContext{}
	}
	return s.sc
}

// Set records an attribute. Values are kept as string, int64, bool or float64.
func (s *Span) Set(key string, v any) {
	if s == nil {
		return
	}
	switch x := v.(type) {
	case string, int64, bool, float64:
	case int:
		v = int64(x)
	case error:
		v = x.Error()
	case fmt.Stringer:
		v = x.String()
	default:
		v = fmt.Sprint(x)
	}
	s.mu.Lock()
	s.attrs = append(s.attrs, attr{key, v})
	s.mu.Unlock()
}

// Fail marks the span as an error.
func (s *Span) Fail(err error) {
	if s == nil || err == nil {
		return
	}
	s.mu.Lock()
	s.status, s.msg = 2, err.Error()
	s.mu.Unlock()
}

// End finishes the span now and hands it to the exporter.
func (s *Span) End() { s.EndAt(time.Now()) }

// EndAt finishes the span at a given time. Only the first call counts.
func (s *Span) EndAt(at time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	s.ended, s.end = true, at
	s.mu.Unlock()
	if s.sc.Sampled && s.t != nil && s.t.exp != nil {
		s.t.exp.add(s)
	}
}

// Tracer makes spans for one service. A nil *Tracer makes no spans.
type Tracer struct {
	service string
	exp     *exporter
}

// New returns a tracer for service that exports to an OTLP/HTTP traces
// URL (such as http://tempo:4318/v1/traces); with an empty URL it exports
// nothing but still propagates traces.
func New(service, tracesURL string, opts ...Option) *Tracer {
	t := &Tracer{service: service}
	if tracesURL != "" {
		t.exp = newExporter(service, tracesURL, opts...)
	}
	return t
}

// Exporting reports whether spans are sent anywhere.
func (t *Tracer) Exporting() bool { return t != nil && t.exp != nil }

// Shutdown sends what's left and stops the exporter.
func (t *Tracer) Shutdown(ctx context.Context) error {
	if t == nil || t.exp == nil {
		return nil
	}
	return t.exp.shutdown(ctx)
}

type ctxKey struct{}

// remote is a parent span from another process.
type remote struct{ sc SpanContext }

// Start begins a span as a child of whatever span ctx holds (local or
// remote), or as a new trace.
func (t *Tracer) Start(ctx context.Context, name string, kind Kind) (context.Context, *Span) {
	return t.StartAt(ctx, name, kind, time.Now())
}

// StartAt is Start with an explicit start time.
func (t *Tracer) StartAt(ctx context.Context, name string, kind Kind, at time.Time) (context.Context, *Span) {
	if t == nil {
		return ctx, nil
	}
	s := &Span{t: t, name: name, kind: kind, start: at}
	switch p := ctx.Value(ctxKey{}).(type) {
	case *Span:
		s.sc.TraceID, s.parent, s.sc.Sampled = p.sc.TraceID, p.sc.SpanID, p.sc.Sampled
	case remote:
		s.sc.TraceID, s.parent, s.sc.Sampled = p.sc.TraceID, p.sc.SpanID, p.sc.Sampled
	default:
		s.sc.Sampled = true
		randomize(s.sc.TraceID[:])
	}
	randomize(s.sc.SpanID[:])
	return context.WithValue(ctx, ctxKey{}, s), s
}

// FromContext returns the local span ctx holds, or nil.
func FromContext(ctx context.Context) *Span {
	s, _ := ctx.Value(ctxKey{}).(*Span)
	return s
}

// Child starts a span under the one in ctx, with that span's tracer. With
// no local span in ctx it returns ctx and a nil span.
func Child(ctx context.Context, name string, kind Kind) (context.Context, *Span) {
	return ChildAt(ctx, name, kind, time.Now())
}

// ChildAt is Child with an explicit start time.
func ChildAt(ctx context.Context, name string, kind Kind, at time.Time) (context.Context, *Span) {
	p := FromContext(ctx)
	if p == nil {
		return ctx, nil
	}
	return p.t.StartAt(ctx, name, kind, at)
}

// Inject writes the traceparent of the span in ctx (local or remote) into h.
func Inject(ctx context.Context, h http.Header) {
	if tp := Traceparent(ctx); tp != "" {
		h.Set("traceparent", tp)
	}
}

// Traceparent is the header value for the span in ctx (local or remote),
// or "" when there is none.
func Traceparent(ctx context.Context) string {
	switch p := ctx.Value(ctxKey{}).(type) {
	case *Span:
		return p.sc.Traceparent()
	case remote:
		return p.sc.Traceparent()
	}
	return ""
}

// WithRemote makes the span named by a traceparent the parent of spans
// started from the returned context. An invalid header leaves ctx alone.
func WithRemote(ctx context.Context, traceparent string) context.Context {
	if sc, ok := Parse(traceparent); ok {
		return context.WithValue(ctx, ctxKey{}, remote{sc})
	}
	return ctx
}

// Middleware gives each request a server span, continuing the caller's
// trace when it sent a traceparent. The span is named after the route the
// ServeMux matched, so IDs in paths don't make every name unique.
func (t *Tracer) Middleware(next http.Handler) http.Handler {
	if t == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := WithRemote(r.Context(), r.Header.Get("traceparent"))
		ctx, span := t.Start(ctx, r.Method, Server)
		rw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
		r = r.WithContext(ctx)
		defer func() {
			name := r.Pattern
			if name == "" || strings.HasSuffix(name, "/") {
				name = r.Method + " " + r.URL.Path
			} else if !strings.Contains(name, " ") {
				name = r.Method + " " + name
			}
			span.name = name
			span.Set("http.request.method", r.Method)
			span.Set("url.path", r.URL.Path)
			span.Set("http.response.status_code", rw.code)
			if rw.code >= 500 {
				span.Fail(errors.New(http.StatusText(rw.code)))
			}
			span.End()
		}()
		next.ServeHTTP(rw, r)
	})
}

type statusWriter struct {
	http.ResponseWriter
	code  int
	wrote bool
}

func (w *statusWriter) WriteHeader(code int) {
	if !w.wrote {
		w.code, w.wrote = code, true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	w.wrote = true
	return w.ResponseWriter.Write(b)
}

// Flush keeps Server-Sent Events working through the wrapper.
func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the real writer.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func randomize(b []byte) {
	for {
		_, _ = rand.Read(b)
		for _, x := range b {
			if x != 0 {
				return
			}
		}
	}
}
