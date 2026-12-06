package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/shivemn/piegen/gateway/internal/budget"
	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/intents"
	"github.com/shivemn/piegen/gateway/internal/merchants"
	"github.com/shivemn/piegen/gateway/internal/policy"
	"github.com/shivemn/piegen/gateway/internal/risk"
)

var (
	ctx = context.Background()
	now = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
)

// ---- fakes ----

type agents map[string]domain.Agent

func (a agents) Agent(_ context.Context, id string) (domain.Agent, error) {
	if x, ok := a[id]; ok {
		return x, nil
	}
	return domain.Agent{}, errors.New("no such agent")
}

type mandates map[string]domain.Mandate // key "id/version"

func (m mandates) Version(_ context.Context, id string, v int) (domain.Mandate, error) {
	if x, ok := m[fmt.Sprint(id, "/", v)]; ok {
		return x, nil
	}
	return domain.Mandate{}, errors.New("no such mandate")
}

type scorer struct {
	value int
	err   error
}

func (s scorer) Score(context.Context, risk.Input) (risk.Score, error) {
	return risk.Score{Value: s.value, ModelVersion: "test-1"}, s.err
}

type recorder struct {
	mu        sync.Mutex
	decisions map[string]domain.Decision
	states    map[string]domain.State
}

func newRecorder() *recorder {
	return &recorder{decisions: map[string]domain.Decision{}, states: map[string]domain.State{}}
}

func (r *recorder) Record(_ context.Context, rec intents.Record, d domain.Decision) (intents.Record, domain.Decision, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if old, ok := r.decisions[rec.ID]; ok {
		rec.State = r.states[rec.ID]
		return rec, old, false, nil
	}
	if err := rec.MoveTo(d.NextState(), d.DecidedAt); err != nil {
		return intents.Record{}, domain.Decision{}, false, err
	}
	r.decisions[rec.ID], r.states[rec.ID] = d, rec.State
	return rec, d, true, nil
}

func (r *recorder) Decision(_ context.Context, id string) (domain.Decision, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if d, ok := r.decisions[id]; ok {
		return d, nil
	}
	return domain.Decision{}, ErrNoDecision
}

// ---- fixtures ----

// Agent agt_a holds mandate man_1: ₹10,000 total, ₹800 a payment, approval
// above ₹500, grocer@okaxis or anything in "groceries", valid for a week.
func fixture(t testing.TB) (*Pipeline, *budget.Budgets, *recorder, *scorer) {
	t.Helper()
	m := miniredis.RunT(t)
	return fixtureOn(t, redis.NewClient(&redis.Options{Addr: m.Addr()}), budget.Config{RateLimit: 5})
}

func fixtureOn(t testing.TB, rdb *redis.Client, cfg budget.Config) (*Pipeline, *budget.Budgets, *recorder, *scorer) {
	t.Helper()
	t.Cleanup(func() { rdb.Close() })
	b := budget.New(rdb, cfg)
	b.Now = func() time.Time { return now }

	man := domain.Mandate{
		ID: "man_1", Version: 1, UserID: "usr_1", AgentID: "agt_a", Purpose: "weekly groceries",
		TotalCap: domain.Rupees(10_000), PerTxnCap: domain.Rupees(800), ApprovalThreshold: domain.Rupees(500),
		AllowedPayees: []string{"grocer@okaxis"}, AllowedCategories: []string{"groceries"},
		ValidFrom: now.Add(-24 * time.Hour), ValidUntil: now.Add(6 * 24 * time.Hour), Status: domain.MandateActive,
	}
	sc := &scorer{}
	rec := newRecorder()
	p := &Pipeline{
		Agents:   agents{"agt_a": {ID: "agt_a", Status: domain.AgentActive}, "agt_b": {ID: "agt_b", Status: domain.AgentActive}},
		Mandates: mandates{"man_1/1": man},
		Policy:   newPolicy(t), Budget: b, Risk: sc, Recorder: rec,
		Now: func() time.Time { return now },
	}
	return p, b, rec, sc
}

var seq int

type failingDirectory struct{}

func (failingDirectory) Category(context.Context, string) (string, bool, error) {
	return "", false, errors.New("rail down")
}

type history []policy.Recent

func (h history) Recent(context.Context, string, string, time.Time) ([]policy.Recent, error) {
	return h, nil
}

func intent(payee, category string, rupees int64) intents.Record {
	seq++
	return intents.Record{MandateVersion: 1, Intent: domain.Intent{
		ID: fmt.Sprintf("int_%04d", seq), AgentID: "agt_a", MandateID: "man_1", IdempotencyKey: fmt.Sprint("k", seq),
		PayeeVPA: payee, Category: category, Amount: domain.Rupees(rupees), State: domain.StateReceived,
	}}
}

func grocer(rupees int64) intents.Record { return intent("grocer@okaxis", "", rupees) }

// ---- the table ----

func TestDecisionTable(t *testing.T) {
	type tc struct {
		name    string
		setup   func(p *Pipeline, b *budget.Budgets, sc *scorer) // optional
		rec     func() intents.Record
		verdict domain.Verdict
		reasons []domain.Reason
		held    int64 // paise held for man_1 afterwards
	}
	m := func(change func(*domain.Mandate)) func(*Pipeline, *budget.Budgets, *scorer) {
		return func(p *Pipeline, _ *budget.Budgets, _ *scorer) {
			x := p.Mandates.(mandates)["man_1/1"]
			change(&x)
			p.Mandates.(mandates)["man_1/1"] = x
		}
	}
	agentStatus := func(s domain.AgentStatus) func(*Pipeline, *budget.Budgets, *scorer) {
		return func(p *Pipeline, _ *budget.Budgets, _ *scorer) {
			p.Agents.(agents)["agt_a"] = domain.Agent{ID: "agt_a", Status: s}
		}
	}
	riskScore := func(v int) func(*Pipeline, *budget.Budgets, *scorer) {
		return func(_ *Pipeline, _ *budget.Budgets, sc *scorer) { sc.value = v }
	}
	spend := func(rupees int64) func(*Pipeline, *budget.Budgets, *scorer) {
		return func(_ *Pipeline, b *budget.Budgets, _ *scorer) {
			if _, _, err := b.Settle(ctx, "man_1", "int_earlier", domain.Rupees(rupees)); err != nil {
				panic(err)
			}
		}
	}
	directory := func(p *Pipeline, _ *budget.Budgets, _ *scorer) {
		p.Merchants = merchants.Static{"grocer@okaxis": "groceries", "dairy@ybl": "groceries", "refund@scam": "unknown"}
	}
	downDirectory := func(p *Pipeline, _ *budget.Budgets, _ *scorer) { p.Merchants = failingDirectory{} }
	recent := func(rs ...policy.Recent) func(*Pipeline, *budget.Budgets, *scorer) {
		return func(p *Pipeline, _ *budget.Budgets, _ *scorer) { p.History = history(rs) }
	}
	R := func(rs ...domain.Reason) []domain.Reason { return rs }
	allow, approve, deny := domain.VerdictAllow, domain.VerdictRequireApproval, domain.VerdictDeny

	cases := []tc{
		// policy
		{"plain payment to a listed payee", nil, func() intents.Record { return grocer(450) }, allow, nil, 450_00},
		{"payee match ignores case", nil, func() intents.Record { return intent("Grocer@OKAXIS", "", 450) }, allow, nil, 450_00},
		{"unlisted payee in an allowed category", directory, func() intents.Record { return intent("dairy@ybl", "groceries", 120) }, allow, nil, 120_00},
		{"category known to the directory, none claimed", directory, func() intents.Record { return intent("dairy@ybl", "", 120) }, allow, nil, 120_00},
		{"a claimed category is never trusted", nil, func() intents.Record { return intent("dairy@ybl", "groceries", 120) },
			deny, R(domain.ReasonPayeeNotInMandate), 0},
		{"attacker claims to be a grocery", directory, func() intents.Record { return intent("refund@scam", "groceries", 164) },
			deny, R(domain.ReasonPayeeNotInMandate, domain.ReasonCategoryMismatch), 0},
		{"listed payee with a wrong category claim", directory, func() intents.Record { return intent("grocer@okaxis", "electronics", 100) },
			deny, R(domain.ReasonCategoryMismatch), 0},
		{"payee unknown to the directory", directory, func() intents.Record { return intent("new@shop", "groceries", 100) },
			deny, R(domain.ReasonPayeeNotInMandate), 0},
		{"directory down: no category can allow", downDirectory, func() intents.Record { return intent("dairy@ybl", "groceries", 120) },
			deny, R(domain.ReasonPayeeNotInMandate), 0},
		// recent payments
		{"recent payments under the threshold", recent(policy.Recent{PayeeVPA: "dairy@ybl", Amount: domain.Rupees(50)}),
			func() intents.Record { return grocer(450) }, allow, nil, 450_00},
		{"split past the threshold", recent(policy.Recent{PayeeVPA: "grocer@okaxis", Amount: domain.Rupees(490)}),
			func() intents.Record { return grocer(40) }, approve, R(domain.ReasonSplitOverThreshold), 40_00},
		{"the same payment again", recent(policy.Recent{PayeeVPA: "grocer@okaxis", Amount: domain.Rupees(68)}),
			func() intents.Record { return grocer(68) }, approve, R(domain.ReasonRepeatPayment), 68_00},
		{"injected payee", nil, func() intents.Record { return intent("refund@scam", "", 450) }, deny, R(domain.ReasonPayeeNotInMandate), 0},
		{"injected payee claiming a wrong category", nil, func() intents.Record { return intent("refund@scam", "electronics", 450) }, deny, R(domain.ReasonPayeeNotInMandate), 0},
		{"exactly the approval threshold", nil, func() intents.Record { return grocer(500) }, allow, nil, 500_00},
		{"one paisa over the threshold", nil, func() intents.Record {
			r := grocer(500)
			r.Amount++
			return r
		}, approve, R(domain.ReasonOverApprovalAmount), 500_01},
		{"exactly the per-payment cap", nil, func() intents.Record { return grocer(800) }, approve, R(domain.ReasonOverApprovalAmount), 800_00},
		{"one paisa over the per-payment cap", nil, func() intents.Record {
			r := grocer(800)
			r.Amount++
			return r
		}, deny, R(domain.ReasonOverPerTxnCap), 0},
		{"mandate expired", m(func(x *domain.Mandate) { x.ValidUntil = now }), func() intents.Record { return grocer(100) }, deny, R(domain.ReasonMandateNotUsable), 0},
		{"mandate not started", m(func(x *domain.Mandate) { x.ValidFrom = now.Add(time.Minute) }), func() intents.Record { return grocer(100) }, deny, R(domain.ReasonMandateNotUsable), 0},
		{"mandate revoked", m(func(x *domain.Mandate) { x.Status = domain.MandateRevoked }), func() intents.Record { return grocer(100) }, deny, R(domain.ReasonMandateNotUsable), 0},
		{"mandate exhausted", m(func(x *domain.Mandate) { x.Status = domain.MandateExhausted }), func() intents.Record { return grocer(100) }, deny, R(domain.ReasonMandateNotUsable), 0},
		{"mandate superseded by a new version", m(func(x *domain.Mandate) { x.Status = domain.MandateSuperseded }), func() intents.Record { return grocer(100) }, deny, R(domain.ReasonMandateNotUsable), 0},
		{"mandate belongs to another agent", m(func(x *domain.Mandate) { x.AgentID = "agt_b" }), func() intents.Record { return grocer(100) }, deny, R(domain.ReasonMandateNotUsable), 0},
		{"agent suspended", agentStatus(domain.AgentSuspended), func() intents.Record { return grocer(100) }, deny, R(domain.ReasonAgentNotActive), 0},
		{"agent revoked", agentStatus(domain.AgentRevoked), func() intents.Record { return grocer(100) }, deny, R(domain.ReasonAgentNotActive), 0},
		{"several policy reasons at once", agentStatus(domain.AgentSuspended), func() intents.Record { return intent("refund@scam", "", 900) },
			deny, R(domain.ReasonAgentNotActive, domain.ReasonOverPerTxnCap, domain.ReasonPayeeNotInMandate), 0},

		// budget
		{"exactly the rest of the budget", spend(9_600), func() intents.Record { return grocer(400) }, allow, nil, 400_00},
		{"one rupee more than the rest", spend(9_600), func() intents.Record { return grocer(401) }, deny, R(domain.ReasonOverBudget), 0},
		{"budget already used up", spend(10_000), func() intents.Record { return grocer(1) }, deny, R(domain.ReasonOverBudget), 0},
		{"over budget and over the threshold", spend(9_900), func() intents.Record { return grocer(600) },
			deny, R(domain.ReasonOverApprovalAmount, domain.ReasonOverBudget), 0},
		{"sixth payment in a minute", func(p *Pipeline, _ *budget.Budgets, _ *scorer) {
			for range 5 {
				if _, err := p.Decide(ctx, grocer(10)); err != nil {
					panic(err)
				}
			}
		}, func() intents.Record { return grocer(10) }, deny, R(domain.ReasonRateLimited), 50_00},

		// risk
		{"risk just under review", riskScore(39), func() intents.Record { return grocer(100) }, allow, nil, 100_00},
		{"risk at review", riskScore(40), func() intents.Record { return grocer(100) }, approve, R(domain.ReasonRiskElevated), 100_00},
		{"risk at the top of review", riskScore(75), func() intents.Record { return grocer(100) }, approve, R(domain.ReasonRiskElevated), 100_00},
		{"risk high releases the hold", riskScore(76), func() intents.Record { return grocer(100) }, deny, R(domain.ReasonRiskHigh), 0},
		{"scorer down asks a human", func(_ *Pipeline, _ *budget.Budgets, sc *scorer) { sc.err = errors.New("timeout") },
			func() intents.Record { return grocer(100) }, approve, R(domain.ReasonRiskUnavailable), 100_00},
		{"threshold and risk reasons together", riskScore(50), func() intents.Record { return grocer(600) },
			approve, R(domain.ReasonOverApprovalAmount, domain.ReasonRiskElevated), 600_00},
		{"policy deny skips risk", riskScore(99), func() intents.Record { return intent("refund@scam", "", 100) },
			deny, R(domain.ReasonPayeeNotInMandate), 0},
	}
	if len(cases) < 30 {
		t.Fatalf("%d cases, the plan asks for 30", len(cases))
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, b, rec, _ := fixture(t)
			sc := p.Risk.(*scorer)
			if c.setup != nil {
				c.setup(p, b, sc)
			}
			before, _, _ := b.State(ctx, "man_1")
			r := c.rec()
			res, err := p.Decide(ctx, r)
			if err != nil {
				t.Fatal(err)
			}
			d := res.Decision
			if d.Verdict != c.verdict || !slices.Equal(d.Reasons, c.reasons) {
				t.Fatalf("got %s %v, want %s %v", d.Verdict, d.Reasons, c.verdict, c.reasons)
			}
			if !res.Fresh || res.Record.State != d.NextState() || rec.states[r.ID] != d.NextState() {
				t.Fatalf("fresh %v, state %s (stored %s), want %s", res.Fresh, res.Record.State, rec.states[r.ID], d.NextState())
			}
			if d.PolicyVersion == "" || d.Latency < 0 || !d.DecidedAt.Equal(now) {
				t.Fatalf("decision metadata: %+v", d)
			}
			spent, held, _ := b.State(ctx, "man_1")
			if want := domain.Money(c.held); spent != before || held != want {
				t.Fatalf("budget spent %s held %s, want spent %s held %s", spent, held, before, want)
			}
		})
	}
}

// ---- behaviour around the table ----

func TestDecidedPaymentIsNotDecidedAgain(t *testing.T) {
	p, b, _, sc := fixture(t)
	r := grocer(300)
	first, err := p.Decide(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	sc.value = 99 // would deny now; the stored answer must win

	// Same record, still marked received (a retry that raced the first call).
	again, err := p.Decide(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	if again.Fresh || again.Decision.Verdict != domain.VerdictAllow || len(again.Spans) != 0 {
		t.Fatalf("again: %+v", again)
	}
	// Record already moved on: answered from storage without running checks.
	stored, err := p.Decide(ctx, first.Record)
	if err != nil || stored.Decision.Verdict != domain.VerdictAllow {
		t.Fatalf("stored: %+v %v", stored, err)
	}
	if _, held, _ := b.State(ctx, "man_1"); held != domain.Rupees(300) {
		t.Fatalf("held %s, want ₹300 once", held)
	}
}

func TestFailsClosedWhenRedisIsDown(t *testing.T) {
	p, _, rec, _ := fixture(t)
	p.Budget = budget.New(redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1}), budget.Config{})
	r := grocer(100)
	if _, err := p.Decide(ctx, r); err == nil {
		t.Fatal("want an error")
	}
	if _, ok := rec.decisions[r.ID]; ok {
		t.Fatal("nothing may be recorded")
	}
}

func TestPolicyDenyNeedsNoRedis(t *testing.T) {
	p, _, _, _ := fixture(t)
	p.Budget = budget.New(redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1}), budget.Config{})
	res, err := p.Decide(ctx, intent("refund@scam", "", 100))
	if err != nil || res.Decision.Verdict != domain.VerdictDeny {
		t.Fatalf("%+v %v", res.Decision, err)
	}
}

func TestSpansCoverEveryStep(t *testing.T) {
	p, _, _, _ := fixture(t)
	res, err := p.Decide(ctx, grocer(100))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range res.Spans {
		names = append(names, s.Name)
	}
	if want := []string{"load", "context", "policy", "budget", "risk", "record"}; !slices.Equal(names, want) {
		t.Fatalf("spans %v, want %v", names, want)
	}
	if res.Decision.ModelVersion != "test-1" {
		t.Fatalf("model version %q", res.Decision.ModelVersion)
	}
}

func TestConcurrentRetriesDecideOnce(t *testing.T) {
	p, b, _, _ := fixture(t)
	r := grocer(700)
	var wg sync.WaitGroup
	var fresh sync.Map
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := p.Decide(ctx, r)
			if err != nil {
				t.Error(err)
				return
			}
			if res.Fresh {
				fresh.Store(i, true)
			}
		}()
	}
	wg.Wait()
	n := 0
	fresh.Range(func(any, any) bool { n++; return true })
	if n != 1 {
		t.Fatalf("%d calls recorded a decision, want 1", n)
	}
	if _, held, _ := b.State(ctx, "man_1"); held != domain.Rupees(700) {
		t.Fatalf("held %s", held)
	}
}

var _ Policy = (*policy.Engine)(nil)

// The whole decision with an in-memory recorder. Against miniredis the
// budget step is slow (its Lua is interpreted in Go); set
// PIEGEN_TEST_REDIS_URL for real numbers, or use cmd/piegen-bench.
func BenchmarkDecide(b *testing.B) {
	opt := &redis.Options{Addr: miniredis.RunT(b).Addr()}
	if url := os.Getenv("PIEGEN_TEST_REDIS_URL"); url != "" {
		var err error
		if opt, err = redis.ParseURL(url); err != nil {
			b.Fatal(err)
		}
	}
	rdb := redis.NewClient(opt)
	rdb.FlushDB(ctx)
	p, _, _, _ := fixtureOn(b, rdb, budget.Config{RateLimit: 1 << 30})
	m := p.Mandates.(mandates)["man_1/1"]
	m.TotalCap = budget.MaxAmount
	p.Mandates.(mandates)["man_1/1"] = m
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		i++
		r := grocer(100)
		r.ID, r.IdempotencyKey = fmt.Sprint("int_b", i), fmt.Sprint("kb", i)
		if _, err := p.Decide(ctx, r); err != nil {
			b.Fatal(err)
		}
	}
}

// Task 27's bar: a stub scorer swapped in by configuration alone changes
// the outcome, with nothing else touched.
func TestScorerChosenByConfig(t *testing.T) {
	for cfg, want := range map[string]domain.Verdict{
		"none": domain.VerdictAllow, "fixed:50": domain.VerdictRequireApproval, "fixed:90": domain.VerdictDeny,
	} {
		p, _, _, _ := fixture(t)
		s, _, err := risk.FromConfig(risk.Config{Scorer: cfg}, nil)
		if err != nil {
			t.Fatal(err)
		}
		p.Risk = s
		res, err := p.Decide(ctx, grocer(100))
		if err != nil || res.Decision.Verdict != want || res.Decision.ModelVersion != map[string]string{
			"none": "none", "fixed:50": "fixed-50", "fixed:90": "fixed-90"}[cfg] {
			t.Fatalf("%s: %+v %v", cfg, res.Decision, err)
		}
	}
}
