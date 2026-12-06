package tracing

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTraceparentRoundTrip(t *testing.T) {
	const h = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	sc, ok := Parse(h)
	if !ok || !sc.Sampled || sc.Traceparent() != h || sc.TraceIDString() != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("parse %q: %+v %v", h, sc, ok)
	}
	for _, bad := range []string{"", "00-abc", "ff-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		"00-00000000000000000000000000000000-00f067aa0ba902b7-01", "00-4bf92f3577b34da6a3ce929d0e0e4736-0000000000000000-01",
		"00-4bf92f3577b34da6a3ce929d0e0e473z-00f067aa0ba902b7-01", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01-extra"} {
		if _, ok := Parse(bad); ok {
			t.Errorf("accepted %q", bad)
		}
	}
	// a future version may append fields
	if _, ok := Parse("01-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01-what-ever"); !ok {
		t.Error("rejected a later version")
	}
}

// collector is an OTLP/HTTP receiver that keeps what it's sent.
type collector struct {
	mu    sync.Mutex
	spans []map[string]any
	svc   []string
}

func (c *collector) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ResourceSpans []struct {
			Resource struct {
				Attributes []struct {
					Key   string
					Value map[string]any
				}
			}
			ScopeSpans []struct{ Spans []map[string]any }
		}
	}
	raw, _ := io.ReadAll(r.Body)
	if r.URL.Path != "/v1/traces" || r.Header.Get("Content-Type") != "application/json" || json.Unmarshal(raw, &req) != nil {
		http.Error(w, "bad", http.StatusBadRequest)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, rs := range req.ResourceSpans {
		svc := ""
		for _, a := range rs.Resource.Attributes {
			if a.Key == "service.name" {
				svc, _ = a.Value["stringValue"].(string)
			}
		}
		for _, ss := range rs.ScopeSpans {
			for _, s := range ss.Spans {
				c.spans = append(c.spans, s)
				c.svc = append(c.svc, svc)
			}
		}
	}
}

func (c *collector) byName() map[string]map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[string]map[string]any{}
	for i, s := range c.spans {
		s["service"] = c.svc[i]
		out[s["name"].(string)] = s
	}
	return out
}

func TestOneTraceAcrossTwoServices(t *testing.T) {
	col := &collector{}
	recv := httptest.NewServer(col)
	defer recv.Close()

	down := New("downstream", recv.URL+"/v1/traces", WithInterval(10*time.Millisecond))
	mux := http.NewServeMux()
	mux.HandleFunc("POST /pay/{id}", func(w http.ResponseWriter, r *http.Request) {
		_, s := Child(r.Context(), "settle", Internal)
		s.Set("amount_paise", 16400)
		s.End()
		w.WriteHeader(http.StatusAccepted)
	})
	srv := httptest.NewServer(down.Middleware(mux))
	defer srv.Close()

	up := New("upstream", recv.URL+"/v1/traces", WithInterval(10*time.Millisecond))
	ctx, root := up.Start(context.Background(), "pay tool", Client)
	cctx, call := Child(ctx, "POST /pay", Client)
	req, _ := http.NewRequestWithContext(cctx, http.MethodPost, srv.URL+"/pay/int_1", nil)
	Inject(cctx, req.Header)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	call.Fail(errors.New("just to see the status"))
	call.End()
	root.End()

	ctx2, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := down.Shutdown(ctx2); err != nil {
		t.Fatal(err)
	}
	if err := up.Shutdown(ctx2); err != nil {
		t.Fatal(err)
	}

	got := col.byName()
	want := map[string]string{"pay tool": "", "POST /pay": "pay tool", "POST /pay/{id}": "POST /pay", "settle": "POST /pay/{id}"}
	for name, parent := range want {
		s, ok := got[name]
		if !ok {
			t.Fatalf("no span %q in %v", name, got)
		}
		if s["traceId"] != root.Context().TraceIDString() {
			t.Errorf("%s is in trace %v", name, s["traceId"])
		}
		if parent == "" {
			if _, has := s["parentSpanId"]; has {
				t.Errorf("root has a parent")
			}
			continue
		}
		if s["parentSpanId"] != got[parent]["spanId"] {
			t.Errorf("%s's parent is %v, want %s", name, s["parentSpanId"], parent)
		}
	}
	if got["POST /pay/{id}"]["service"] != "downstream" || got["pay tool"]["service"] != "upstream" {
		t.Errorf("services: %v %v", got["POST /pay/{id}"]["service"], got["pay tool"]["service"])
	}
	if got["POST /pay/{id}"]["kind"] != float64(Server) {
		t.Errorf("server span kind %v", got["POST /pay/{id}"]["kind"])
	}
	if st, _ := got["POST /pay"]["status"].(map[string]any); st["code"] != float64(2) {
		t.Errorf("failed span status %v", got["POST /pay"]["status"])
	}
	attrs, _ := json.Marshal(got["settle"]["attributes"])
	if !strings.Contains(string(attrs), `{"key":"amount_paise","value":{"intValue":"16400"}}`) {
		t.Errorf("attributes %s", attrs)
	}
	if s, e := got["settle"]["startTimeUnixNano"].(string), got["settle"]["endTimeUnixNano"].(string); s == "" || e < s {
		t.Errorf("times %s %s", s, e)
	}
}

func TestNoExporterStillPropagates(t *testing.T) {
	tr := New("quiet", "")
	ctx, s := tr.Start(context.Background(), "x", Server)
	h := http.Header{}
	Inject(ctx, h)
	sc, ok := Parse(h.Get("traceparent"))
	if !ok || sc != s.Context() || tr.Exporting() {
		t.Fatalf("propagation without export: %v %+v", ok, sc)
	}
	s.End()

	// a nil tracer and nil spans are harmless
	var none *Tracer
	_, ns := none.Start(context.Background(), "y", Internal)
	ns.Set("k", 1)
	ns.Fail(errors.New("x"))
	ns.End()
	if _, c := Child(context.Background(), "z", Internal); c != nil {
		t.Fatal("child of nothing")
	}
}

func TestUnsampledParentIsNotExported(t *testing.T) {
	col := &collector{}
	recv := httptest.NewServer(col)
	defer recv.Close()
	tr := New("svc", recv.URL+"/v1/traces", WithInterval(5*time.Millisecond))
	ctx := WithRemote(context.Background(), "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-00")
	_, s := tr.Start(ctx, "quiet", Server)
	s.End()
	ctx2, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = tr.Shutdown(ctx2)
	if len(col.byName()) != 0 {
		t.Fatal("exported a span its caller didn't sample")
	}
}
