// Package metrics serves Prometheus metrics in the text exposition format,
// with the three kinds the gateway needs: counters, histograms, and gauges
// read when scraped. It has no dependencies; see ADR 0010.
package metrics

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Registry holds every metric and writes them out.
type Registry struct {
	mu      sync.Mutex
	metrics []metric
}

type metric interface {
	name() string
	write(w io.Writer, ctx context.Context)
}

func (r *Registry) add(m metric) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, x := range r.metrics {
		if x.name() == m.name() {
			panic("metrics: " + m.name() + " registered twice")
		}
	}
	r.metrics = append(r.metrics, m)
}

// Handler serves the registry for Prometheus to scrape.
func (r *Registry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		r.WriteTo(req.Context(), w)
	})
}

// WriteTo writes every metric, sorted by name.
func (r *Registry) WriteTo(ctx context.Context, w io.Writer) {
	r.mu.Lock()
	ms := append([]metric(nil), r.metrics...)
	r.mu.Unlock()
	sort.Slice(ms, func(i, j int) bool { return ms[i].name() < ms[j].name() })
	for _, m := range ms {
		m.write(w, ctx)
	}
}

func key(values []string) string { return strings.Join(values, "\xff") }

func labelText(names, values []string, extra ...string) string {
	if len(names) == 0 && len(extra) == 0 {
		return ""
	}
	parts := make([]string, 0, len(names)+1)
	for i, n := range names {
		parts = append(parts, n+`="`+escape(values[i])+`"`)
	}
	for i := 0; i+1 < len(extra); i += 2 {
		parts = append(parts, extra[i]+`="`+escape(extra[i+1])+`"`)
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func escape(s string) string {
	return strings.NewReplacer(`\`, `\\`, "\n", `\n`, `"`, `\"`).Replace(s)
}

func header(w io.Writer, name, help, typ string) {
	fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", name, strings.ReplaceAll(help, "\n", " "), name, typ)
}

func num(f float64) string {
	switch {
	case math.IsInf(f, 1):
		return "+Inf"
	case math.IsInf(f, -1):
		return "-Inf"
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// Counter is a monotonically increasing count, split by labels.
type Counter struct {
	n, help string
	labels  []string
	mu      sync.Mutex
	vals    map[string]float64
	keys    map[string][]string
}

// NewCounter registers a counter with the given label names.
func (r *Registry) NewCounter(name, help string, labels ...string) *Counter {
	c := &Counter{n: name, help: help, labels: labels, vals: map[string]float64{}, keys: map[string][]string{}}
	r.add(c)
	return c
}

// Add increases the series named by values (one per label) by v (v >= 0).
func (c *Counter) Add(v float64, values ...string) {
	if v < 0 || len(values) != len(c.labels) {
		return
	}
	k := key(values)
	c.mu.Lock()
	c.vals[k] += v
	c.keys[k] = values
	c.mu.Unlock()
}

// Inc adds one.
func (c *Counter) Inc(values ...string) { c.Add(1, values...) }

func (c *Counter) name() string { return c.n }

func (c *Counter) write(w io.Writer, _ context.Context) {
	header(w, c.n, c.help, "counter")
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, k := range sortedKeys(c.vals) {
		fmt.Fprintf(w, "%s%s %s\n", c.n, labelText(c.labels, c.keys[k]), num(c.vals[k]))
	}
}

// Histogram counts observations into cumulative buckets, split by labels.
type Histogram struct {
	n, help string
	labels  []string
	bounds  []float64
	mu      sync.Mutex
	series  map[string]*hseries
}

type hseries struct {
	values []string
	counts []uint64 // per bucket, not cumulative; the last is +Inf
	sum    float64
	count  uint64
}

// NewHistogram registers a histogram with upper bounds (ascending; +Inf is added).
func (r *Registry) NewHistogram(name, help string, bounds []float64, labels ...string) *Histogram {
	h := &Histogram{n: name, help: help, labels: labels, bounds: bounds, series: map[string]*hseries{}}
	r.add(h)
	return h
}

// Observe records v in the series named by values.
func (h *Histogram) Observe(v float64, values ...string) {
	if len(values) != len(h.labels) || math.IsNaN(v) {
		return
	}
	k := key(values)
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.series[k]
	if s == nil {
		s = &hseries{values: values, counts: make([]uint64, len(h.bounds)+1)}
		h.series[k] = s
	}
	i := sort.SearchFloat64s(h.bounds, v) // first bound >= v
	s.counts[i]++
	s.sum += v
	s.count++
}

// Since observes the seconds elapsed since t0.
func (h *Histogram) Since(t0 time.Time, values ...string) {
	h.Observe(time.Since(t0).Seconds(), values...)
}

func (h *Histogram) name() string { return h.n }

func (h *Histogram) write(w io.Writer, _ context.Context) {
	header(w, h.n, h.help, "histogram")
	h.mu.Lock()
	defer h.mu.Unlock()
	keys := make([]string, 0, len(h.series))
	for k := range h.series {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		s := h.series[k]
		var cum uint64
		for i, b := range append(append([]float64(nil), h.bounds...), math.Inf(1)) {
			cum += s.counts[i]
			fmt.Fprintf(w, "%s_bucket%s %d\n", h.n, labelText(h.labels, s.values, "le", num(b)), cum)
		}
		fmt.Fprintf(w, "%s_sum%s %s\n", h.n, labelText(h.labels, s.values), num(s.sum))
		fmt.Fprintf(w, "%s_count%s %d\n", h.n, labelText(h.labels, s.values), s.count)
	}
}

// GaugeFunc is read when scraped: each call of read returns the current
// value of every series. A read that fails leaves the gauge out of that scrape.
type GaugeFunc struct {
	n, help string
	labels  []string
	read    func(ctx context.Context) (map[string]float64, error) // key: label values joined by \xff
}

// Sample is one series of a GaugeFunc: label values and the value.
type Sample struct {
	Labels []string
	Value  float64
}

// NewGaugeFunc registers a gauge computed at scrape time.
func (r *Registry) NewGaugeFunc(name, help string, labels []string, read func(ctx context.Context) ([]Sample, error)) {
	g := &GaugeFunc{n: name, help: help, labels: labels}
	g.read = func(ctx context.Context) (map[string]float64, error) {
		ss, err := read(ctx)
		if err != nil {
			return nil, err
		}
		out := make(map[string]float64, len(ss))
		for _, s := range ss {
			if len(s.Labels) == len(labels) {
				out[key(s.Labels)] = s.Value
			}
		}
		return out, nil
	}
	r.add(g)
}

func (g *GaugeFunc) name() string { return g.n }

func (g *GaugeFunc) write(w io.Writer, ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	vals, err := g.read(ctx)
	if err != nil {
		return
	}
	header(w, g.n, g.help, "gauge")
	for _, k := range sortedKeys(vals) {
		var values []string
		if len(g.labels) > 0 {
			values = strings.Split(k, "\xff")
		}
		fmt.Fprintf(w, "%s%s %s\n", g.n, labelText(g.labels, values), num(vals[k]))
	}
}

func sortedKeys(m map[string]float64) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
