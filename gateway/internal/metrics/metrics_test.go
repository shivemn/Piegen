package metrics

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestExposition(t *testing.T) {
	var r Registry
	c := r.NewCounter("piegen_decisions_total", "Decisions by verdict.", "verdict")
	c.Inc("allow")
	c.Inc("allow")
	c.Add(3, "deny")
	c.Inc() // wrong label count: ignored
	h := r.NewHistogram("piegen_decision_seconds", "Time to decide.", []float64{0.001, 0.01}, "verdict")
	h.Observe(0.0005, "allow")
	h.Observe(0.001, "allow") // on a bound: counted in that bucket
	h.Observe(0.5, "allow")
	r.NewGaugeFunc("piegen_held_paise", "Money held.", nil, func(context.Context) ([]Sample, error) {
		return []Sample{{Value: 16400}}, nil
	})
	r.NewGaugeFunc("piegen_broken", "Fails to read.", nil, func(context.Context) ([]Sample, error) {
		return nil, errors.New("db down")
	})
	r.NewGaugeFunc("piegen_labels", "Quoting.", []string{"payee"}, func(context.Context) ([]Sample, error) {
		return []Sample{{Labels: []string{`a"b\c`}, Value: 1}}, nil
	})

	var b strings.Builder
	r.WriteTo(context.Background(), &b)
	want := `# HELP piegen_decision_seconds Time to decide.
# TYPE piegen_decision_seconds histogram
piegen_decision_seconds_bucket{verdict="allow",le="0.001"} 2
piegen_decision_seconds_bucket{verdict="allow",le="0.01"} 2
piegen_decision_seconds_bucket{verdict="allow",le="+Inf"} 3
piegen_decision_seconds_sum{verdict="allow"} 0.5015
piegen_decision_seconds_count{verdict="allow"} 3
# HELP piegen_decisions_total Decisions by verdict.
# TYPE piegen_decisions_total counter
piegen_decisions_total{verdict="allow"} 2
piegen_decisions_total{verdict="deny"} 3
# HELP piegen_held_paise Money held.
# TYPE piegen_held_paise gauge
piegen_held_paise 16400
# HELP piegen_labels Quoting.
# TYPE piegen_labels gauge
piegen_labels{payee="a\"b\\c"} 1
`
	if b.String() != want {
		t.Fatalf("got\n%s\nwant\n%s", b.String(), want)
	}
}

func TestDuplicateNamePanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("no panic")
		}
	}()
	var r Registry
	r.NewCounter("x", "x")
	r.NewCounter("x", "x")
}
