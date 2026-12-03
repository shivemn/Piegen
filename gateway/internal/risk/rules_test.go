package risk

import (
	"context"
	"errors"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/shivemn/piegen/gateway/internal/domain"
)

var ctx = context.Background()

// noon IST on a weekday.
var noon = time.Date(2026, 12, 3, 12, 0, 0, 0, ist)

type fakeStore struct {
	f   Features
	err error
}

func (s fakeStore) Features(context.Context, string, string, string, time.Time) (Features, error) {
	return s.f, s.err
}
func (s fakeStore) Observe(context.Context, string, string, domain.Money) error { return nil }

// An agent that has paid about ₹300 (± ₹50) ten times, to known payees.
func usual() Features {
	f := Features{Payments: 10, Mean: 30000, KnownPayee: true, Attempts: 1}
	f.M2 = 5000 * 5000 * 9 // std = ₹50
	return f
}

func input(rupees int64, at time.Time) Input {
	return Input{
		Now:     at,
		Agent:   domain.Agent{ID: "agt_a"},
		Mandate: domain.Mandate{PerTxnCap: domain.Rupees(2000), ApprovalThreshold: domain.Rupees(1000)},
		Payment: domain.Intent{ID: "int_1", PayeeVPA: "dairy@ybl", Amount: domain.Rupees(rupees)},
	}
}

func scoreOf(t *testing.T, f Features, in Input) Score {
	t.Helper()
	s, err := Rules{Store: fakeStore{f: f}}.Score(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if s.ModelVersion != RulesVersion || s.Value < 0 || s.Value > 100 {
		t.Fatalf("score %+v", s)
	}
	return s
}

func TestEachRule(t *testing.T) {
	cases := []struct {
		name    string
		f       func(*Features)
		rupees  int64
		at      time.Time
		value   int
		signals []string
	}{
		{"a normal payment scores 0", nil, 310, noon, 0, nil},

		// 1. amount z-score (mean ₹300, std ₹50)
		{"z just under 2", nil, 399, noon, 0, nil},
		{"z = 2", nil, 400, noon, 20, []string{SignalAmountAboveUsual}},
		{"z = 3", nil, 450, noon, 35, []string{SignalAmountFarAboveUsual}},
		{"far below usual is fine", nil, 10, noon, 0, nil},
		{"too little history: no z-score", func(f *Features) { f.Payments = 4 }, 800, noon, 0, nil},
		{"identical past amounts use a floor, not zero spread", func(f *Features) { f.M2 = 0 }, 330, noon, 0, nil},
		{"identical past amounts, then double", func(f *Features) { f.M2 = 0 }, 600, noon, 35, []string{SignalAmountFarAboveUsual}},

		// 2. new payee
		{"new payee for an agent with history", func(f *Features) { f.KnownPayee = false }, 300, noon, 20, []string{SignalNewPayee}},
		{"new payee for a new agent", func(f *Features) { f.KnownPayee, f.Payments = false, 1 }, 300, noon, 0, nil},

		// 3. burst
		{"three attempts in the window", func(f *Features) { f.Attempts = 3 }, 300, noon, 0, nil},
		{"four attempts", func(f *Features) { f.Attempts = 4 }, 300, noon, 15, []string{SignalBurstMild}},
		{"six attempts", func(f *Features) { f.Attempts = 6 }, 300, noon, 30, []string{SignalBurst}},

		// 4. night-time in IST
		{"23:59 IST", nil, 300, time.Date(2026, 12, 3, 23, 59, 0, 0, ist), 0, nil},
		{"00:00 IST", nil, 300, time.Date(2026, 12, 4, 0, 0, 0, 0, ist), 15, []string{SignalNightTime}},
		{"05:59 IST, given in UTC", nil, 300, time.Date(2026, 12, 4, 0, 29, 0, 0, time.UTC), 15, []string{SignalNightTime}},
		{"06:00 IST", nil, 300, time.Date(2026, 12, 4, 6, 0, 0, 0, ist), 0, nil},

		// 5. just under a limit (threshold ₹1,000, cap ₹2,000); history off so z stays quiet
		{"89% of the threshold", func(f *Features) { f.Payments = 0 }, 890, noon, 0, nil},
		{"90% of the threshold", func(f *Features) { f.Payments = 0 }, 900, noon, 20, []string{SignalJustUnderApproval}},
		{"exactly the threshold", func(f *Features) { f.Payments = 0 }, 1000, noon, 20, []string{SignalJustUnderApproval}},
		{"over the threshold is the policy's business", func(f *Features) { f.Payments = 0 }, 1001, noon, 0, nil},
		{"95% of the cap", func(f *Features) { f.Payments = 0 }, 1900, noon, 15, []string{SignalNearPaymentCap}},

		// combined, most serious first, capped at 100
		{"stolen key pattern", func(f *Features) { f.KnownPayee, f.Attempts = false, 7 }, 1900, time.Date(2026, 12, 4, 3, 0, 0, 0, ist),
			100, []string{SignalAmountFarAboveUsual, SignalBurst, SignalNewPayee, SignalNearPaymentCap, SignalNightTime}},
		{"needs a look, not a block", func(f *Features) { f.KnownPayee = false }, 300, time.Date(2026, 12, 4, 2, 0, 0, 0, ist),
			35, []string{SignalNewPayee, SignalNightTime}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := usual()
			if c.f != nil {
				c.f(&f)
			}
			s := scoreOf(t, f, input(c.rupees, c.at))
			if s.Value != c.value || !slices.Equal(s.Signals, c.signals) {
				t.Fatalf("got %d %v, want %d %v", s.Value, s.Signals, c.value, c.signals)
			}
		})
	}
}

func TestVerdictsFromRules(t *testing.T) {
	f := usual()
	f.KnownPayee, f.Mean = false, 90000 // usually ~₹900, so ₹950 is not unusual in itself
	night := time.Date(2026, 12, 4, 2, 0, 0, 0, ist)
	// new payee + night + just under approval = 55: a human looks
	if v, r := (Thresholds{}).Verdict(scoreOf(t, f, input(950, night)).Value); v != domain.VerdictRequireApproval || r != domain.ReasonRiskElevated {
		t.Fatalf("%s %s", v, r)
	}
}

func TestStoreErrorIsAnError(t *testing.T) {
	if _, err := (Rules{Store: fakeStore{err: errors.New("redis down")}}).Score(ctx, input(300, noon)); err == nil {
		t.Fatal("want error") // the pipeline turns it into require_approval
	}
}

// ---- the Redis feature store ----

func redisStore(t *testing.T) (RedisFeatures, *miniredis.Miniredis) {
	t.Helper()
	m := miniredis.RunT(t)
	return RedisFeatures{Client: redis.NewClient(&redis.Options{Addr: m.Addr()})}, m
}

func TestObserveKeepsMeanAndSpread(t *testing.T) {
	s, _ := redisStore(t)
	amounts := []int64{12000, 30000, 25000, 41000, 18000, 30000, 27500}
	for _, a := range amounts {
		if err := s.Observe(ctx, "agt_a", "Dairy@YBL", domain.Money(a)); err != nil {
			t.Fatal(err)
		}
	}
	f, err := s.Features(ctx, "agt_a", "int_1", "dairy@ybl", noon)
	if err != nil {
		t.Fatal(err)
	}
	var sum, sq float64
	for _, a := range amounts {
		sum += float64(a)
	}
	mean := sum / float64(len(amounts))
	for _, a := range amounts {
		sq += (float64(a) - mean) * (float64(a) - mean)
	}
	std := math.Sqrt(sq / float64(len(amounts)-1))
	if f.Payments != len(amounts) || math.Abs(f.Mean-mean) > 1e-6 || math.Abs(f.Std()-std) > 1e-6 {
		t.Fatalf("got n=%d mean=%f std=%f, want %d %f %f", f.Payments, f.Mean, f.Std(), len(amounts), mean, std)
	}
	if !f.KnownPayee {
		t.Fatal("payee match must ignore case")
	}
	if f2, _ := s.Features(ctx, "agt_a", "int_2", "grocer@okaxis", noon); f2.KnownPayee {
		t.Fatal("unknown payee reported known")
	}
	if f3, _ := s.Features(ctx, "agt_b", "int_3", "dairy@ybl", noon); f3.Payments != 0 || f3.KnownPayee {
		t.Fatal("histories are per agent")
	}
}

func TestAttemptsWindow(t *testing.T) {
	s, _ := redisStore(t)
	at := noon
	for i, want := range []int{1, 2, 3} {
		f, _ := s.Features(ctx, "agt_a", "int_"+string(rune('a'+i)), "x@y", at)
		if f.Attempts != want {
			t.Fatalf("attempt %d: %d", i, f.Attempts)
		}
		at = at.Add(4 * time.Minute)
	}
	// The same payment scored again (a retry) is not a new attempt.
	if f, _ := s.Features(ctx, "agt_a", "int_c", "x@y", at.Add(-4*time.Minute)); f.Attempts != 3 {
		t.Fatalf("rescored: %d", f.Attempts)
	}
	// 12 minutes after the first, it has left the 10-minute window.
	if f, _ := s.Features(ctx, "agt_a", "int_d", "x@y", noon.Add(12*time.Minute)); f.Attempts != 2+1-0 {
		t.Fatalf("window: %d", f.Attempts)
	}
}

func TestHistoryExpires(t *testing.T) {
	s, m := redisStore(t)
	s.Observe(ctx, "agt_a", "x@y", 100)
	if ttl := m.TTL("feat:{agt_a}"); ttl < 89*24*time.Hour {
		t.Fatalf("ttl %v", ttl)
	}
}
