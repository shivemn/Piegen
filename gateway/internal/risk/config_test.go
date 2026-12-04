package risk

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
)

func TestFromConfig(t *testing.T) {
	dir := t.TempDir()
	table := filepath.Join(dir, "payees.json")
	os.WriteFile(table, []byte(`{"Mule01@YBL": 95, "shop@ybl": 0}`), 0o644)
	store := fakeStore{f: usual()}
	in := input(300, noon)

	good := []struct {
		cfg     Config
		value   int
		version string
	}{
		{Config{}, -1, "gbdt-"},
		{Config{Scorer: "model"}, -1, "gbdt-"},
		{Config{Scorer: "rules"}, 0, RulesVersion},
		{Config{Scorer: "none"}, 0, "none"},
		{Config{Scorer: "fixed:60"}, 60, "fixed-60"},
		{Config{Scorer: "fixed:60", Payee: "off"}, 60, "fixed-60"},
		{Config{Scorer: "fixed:10", Payee: "static:" + table}, 10, "fixed-10+payee-static"},
	}
	for _, c := range good {
		s, desc, err := FromConfig(c.cfg, store)
		if err != nil {
			t.Fatalf("%+v: %v", c.cfg, err)
		}
		got, err := s.Score(ctx, in)
		if err != nil || (c.value >= 0 && got.Value != c.value) || !strings.HasPrefix(got.ModelVersion, c.version) || desc == "" {
			t.Fatalf("%+v: %+v %v (%s)", c.cfg, got, err, desc)
		}
	}

	// The stub payee table raises the score for a listed mule, case ignored.
	s, _, _ := FromConfig(Config{Scorer: "fixed:10", Payee: "static:" + table}, store)
	mule := input(300, noon)
	mule.Payment.PayeeVPA = "mule01@ybl"
	if got, _ := s.Score(ctx, mule); got.Value != 95 || !slices.Contains(got.Signals, SignalPayeeRisky) {
		t.Fatalf("mule: %+v", got)
	}

	for _, bad := range []Config{
		{Scorer: "fixed:101"}, {Scorer: "fixed:x"}, {Scorer: "magic"},
		{Payee: "static:" + filepath.Join(dir, "missing.json")}, {Payee: "detektive:localhost:7000"}, {Payee: "maybe"},
	} {
		if _, _, err := FromConfig(bad, store); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
}

// slowPayee answers after delay, or fails.
type slowPayee struct {
	delay time.Duration
	value int
	err   error
	calls atomic.Int32
}

func (p *slowPayee) ScorePayee(ctx context.Context, q PayeeQuery) (PayeeScore, error) {
	p.calls.Add(1)
	select {
	case <-time.After(p.delay):
		return PayeeScore{Value: p.value, ModelVersion: "detektive-test"}, p.err
	case <-ctx.Done():
		return PayeeScore{}, ctx.Err()
	}
}

type slowAgent struct {
	delay time.Duration
	value int
}

func (a slowAgent) Score(context.Context, Input) (Score, error) {
	time.Sleep(a.delay)
	return Score{Value: a.value, ModelVersion: "agent"}, nil
}

func TestPayeeRisk(t *testing.T) {
	small, big := input(500, noon), input(2500, noon) // UnknownAbove defaults to ₹2,000
	cases := []struct {
		name    string
		payee   *slowPayee
		in      Input
		value   int
		signal  string
		version string
	}{
		{"safe payee never lowers the agent score", &slowPayee{value: 5}, small, 30, "", "agent+detektive-test"},
		{"risky payee raises it", &slowPayee{value: 80}, small, 80, SignalPayeeRisky, "agent+detektive-test"},
		{"too slow, small payment: agent score stands", &slowPayee{delay: time.Second, value: 99}, small, 30, SignalPayeeUnknown, "agent+payee-unknown"},
		{"too slow, big payment: a human decides", &slowPayee{delay: time.Second, value: 99}, big, 40, SignalPayeeUnknown, "agent+payee-unknown"},
		{"error, big payment: a human decides", &slowPayee{err: errors.New("unavailable")}, big, 40, SignalPayeeUnknown, "agent+payee-unknown"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := WithPayee{Agent: slowAgent{value: 30}, Payee: c.payee}
			t0 := time.Now()
			got, err := s.Score(ctx, c.in)
			if err != nil {
				t.Fatal(err)
			}
			if took := time.Since(t0); took > 200*time.Millisecond {
				t.Fatalf("took %v: the deadline did not hold", took)
			}
			if got.Value != c.value || got.ModelVersion != c.version || (c.signal != "" && !slices.Contains(got.Signals, c.signal)) {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

// The payee call runs beside the agent score, so it adds no latency when
// it is the faster of the two.
func TestPayeeRiskRunsInParallel(t *testing.T) {
	s := WithPayee{Agent: slowAgent{delay: 15 * time.Millisecond}, Payee: &slowPayee{delay: 15 * time.Millisecond, value: 1}}
	t0 := time.Now()
	got, _ := s.Score(ctx, input(100, noon))
	if took := time.Since(t0); took > 28*time.Millisecond || strings.Contains(got.ModelVersion, "unknown") {
		t.Fatalf("took %v (%+v): not parallel", took, got)
	}
}

func TestStaticPayeesFile(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.json")
	os.WriteFile(bad, []byte(`{"x@ybl": 140}`), 0o644)
	if _, err := LoadStaticPayees(bad); err == nil {
		t.Fatal("risk over 100 accepted")
	}
	s, _ := StaticPayees{"x@ybl": 70}.ScorePayee(ctx, PayeeQuery{PayeeVPA: "y@ybl", Amount: domain.Rupees(1)})
	if s.Value != 0 {
		t.Fatalf("unlisted payee %d", s.Value)
	}
}
