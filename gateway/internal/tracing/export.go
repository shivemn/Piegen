package tracing

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Option tunes the exporter.
type Option func(*exporter)

// WithHTTPClient sets the client spans are posted with.
func WithHTTPClient(c *http.Client) Option { return func(e *exporter) { e.client = c } }

// WithInterval sets how often a partial batch is sent (default 1s).
func WithInterval(d time.Duration) Option { return func(e *exporter) { e.every = d } }

// WithLogger reports export failures.
func WithLogger(l *slog.Logger) Option { return func(e *exporter) { e.log = l } }

// FromEnv builds a tracer from OpenTelemetry's standard variables:
// OTEL_EXPORTER_OTLP_TRACES_ENDPOINT (a full URL), or
// OTEL_EXPORTER_OTLP_ENDPOINT (a base URL; /v1/traces is added), and
// OTEL_SERVICE_NAME (defaults to service).
func FromEnv(service string, opts ...Option) *Tracer {
	if v := os.Getenv("OTEL_SERVICE_NAME"); v != "" {
		service = v
	}
	url := os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT")
	if url == "" {
		if base := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"); base != "" {
			url = strings.TrimRight(base, "/") + "/v1/traces"
		}
	}
	return New(service, url, opts...)
}

const (
	batchSize = 256
	queueSize = 4096
)

type exporter struct {
	service string
	url     string
	client  *http.Client
	every   time.Duration
	log     *slog.Logger

	queue   chan *Span
	stop    chan struct{}
	done    chan struct{}
	once    sync.Once
	mu      sync.Mutex
	dropped int64
}

func newExporter(service, url string, opts ...Option) *exporter {
	e := &exporter{service: service, url: url, every: time.Second,
		queue: make(chan *Span, queueSize), stop: make(chan struct{}), done: make(chan struct{})}
	for _, o := range opts {
		o(e)
	}
	if e.client == nil {
		e.client = &http.Client{Timeout: 5 * time.Second}
	}
	go e.run()
	return e
}

// add queues a finished span; when the queue is full the span is dropped
// rather than slowing the request that made it.
func (e *exporter) add(s *Span) {
	select {
	case e.queue <- s:
	default:
		e.mu.Lock()
		e.dropped++
		e.mu.Unlock()
	}
}

func (e *exporter) run() {
	defer close(e.done)
	tick := time.NewTicker(e.every)
	defer tick.Stop()
	var batch []*Span
	flush := func() {
		if len(batch) > 0 {
			e.send(batch)
			batch = nil
		}
	}
	for {
		select {
		case s := <-e.queue:
			batch = append(batch, s)
			if len(batch) >= batchSize {
				flush()
			}
		case <-tick.C:
			flush()
		case <-e.stop:
			for {
				select {
				case s := <-e.queue:
					batch = append(batch, s)
				default:
					flush()
					return
				}
			}
		}
	}
}

func (e *exporter) shutdown(ctx context.Context) error {
	e.once.Do(func() { close(e.stop) })
	select {
	case <-e.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *exporter) send(batch []*Span) {
	body, err := json.Marshal(Encode(e.service, batch))
	if err != nil {
		return
	}
	req, err := http.NewRequest(http.MethodPost, e.url, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.client.Do(req)
	if err != nil {
		e.warn("trace export failed", err)
		return
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode/100 != 2 {
		e.warn("trace export refused", fmt.Errorf("%s answered %d", e.url, resp.StatusCode))
	}
}

func (e *exporter) warn(msg string, err error) {
	if e.log != nil {
		e.log.Warn(msg, "err", err, "spans_dropped", e.droppedCount())
	}
}

func (e *exporter) droppedCount() int64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.dropped
}

// The OTLP/JSON shapes (opentelemetry-proto, JSON mapping): IDs in hex,
// 64-bit integers as strings, enums as numbers.
type (
	otlpRequest struct {
		ResourceSpans []otlpResourceSpans `json:"resourceSpans"`
	}
	otlpResourceSpans struct {
		Resource   otlpResource     `json:"resource"`
		ScopeSpans []otlpScopeSpans `json:"scopeSpans"`
	}
	otlpResource struct {
		Attributes []otlpKV `json:"attributes"`
	}
	otlpScopeSpans struct {
		Scope otlpScope  `json:"scope"`
		Spans []otlpSpan `json:"spans"`
	}
	otlpScope struct {
		Name string `json:"name"`
	}
	otlpSpan struct {
		TraceID      string      `json:"traceId"`
		SpanID       string      `json:"spanId"`
		ParentSpanID string      `json:"parentSpanId,omitempty"`
		Name         string      `json:"name"`
		Kind         int         `json:"kind"`
		Start        string      `json:"startTimeUnixNano"`
		End          string      `json:"endTimeUnixNano"`
		Attributes   []otlpKV    `json:"attributes,omitempty"`
		Status       *otlpStatus `json:"status,omitempty"`
	}
	otlpStatus struct {
		Code    int    `json:"code"`
		Message string `json:"message,omitempty"`
	}
	otlpKV struct {
		Key   string    `json:"key"`
		Value otlpValue `json:"value"`
	}
	otlpValue struct {
		String *string  `json:"stringValue,omitempty"`
		Int    *string  `json:"intValue,omitempty"`
		Bool   *bool    `json:"boolValue,omitempty"`
		Double *float64 `json:"doubleValue,omitempty"`
	}
)

// Encode renders finished spans as an OTLP ExportTraceServiceRequest in JSON form.
func Encode(service string, spans []*Span) any {
	out := make([]otlpSpan, 0, len(spans))
	for _, s := range spans {
		s.mu.Lock()
		o := otlpSpan{
			TraceID: hex.EncodeToString(s.sc.TraceID[:]), SpanID: hex.EncodeToString(s.sc.SpanID[:]),
			Name: s.name, Kind: int(s.kind),
			Start: strconv.FormatInt(s.start.UnixNano(), 10), End: strconv.FormatInt(s.end.UnixNano(), 10),
		}
		if s.parent != [8]byte{} {
			o.ParentSpanID = hex.EncodeToString(s.parent[:])
		}
		for _, a := range s.attrs {
			o.Attributes = append(o.Attributes, kv(a.key, a.val))
		}
		if s.status != 0 {
			o.Status = &otlpStatus{Code: s.status, Message: s.msg}
		}
		s.mu.Unlock()
		out = append(out, o)
	}
	return otlpRequest{ResourceSpans: []otlpResourceSpans{{
		Resource:   otlpResource{Attributes: []otlpKV{kv("service.name", service)}},
		ScopeSpans: []otlpScopeSpans{{Scope: otlpScope{Name: "piegen"}, Spans: out}},
	}}}
}

func kv(k string, v any) otlpKV {
	var val otlpValue
	switch x := v.(type) {
	case string:
		val.String = &x
	case int64:
		s := strconv.FormatInt(x, 10)
		val.Int = &s
	case bool:
		val.Bool = &x
	case float64:
		val.Double = &x
	default:
		s := fmt.Sprint(x)
		val.String = &s
	}
	return otlpKV{Key: k, Value: val}
}
