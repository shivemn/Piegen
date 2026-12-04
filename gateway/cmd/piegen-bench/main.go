// Command piegen-bench measures how long the gateway takes to decide a
// payment: policy, budget hold, risk score and recording, step by step, as
// percentiles over many payments.
//
//	docker compose -f deploy/docker-compose.yml up -d valkey postgres
//	go run ./gateway/cmd/piegen-bench                        # Redis only, decisions kept in memory
//	go run ./gateway/cmd/piegen-bench -postgres              # also record each decision in Postgres
//	go run ./gateway/cmd/piegen-bench -postgres -readme README.md   # write the table into the README
//
// Environment: PIEGEN_REDIS_URL (default redis://localhost:6379/15, flushed
// first) and, with -postgres, PIEGEN_DATABASE_URL pointing at an empty
// database (migrated up, then rolled back).
package main

import (
	"bytes"
	"context"
	"database/sql"
	"flag"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/redis/go-redis/v9"

	"github.com/shivemn/piegen/gateway/db"
	"github.com/shivemn/piegen/gateway/internal/budget"
	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/intents"
	"github.com/shivemn/piegen/gateway/internal/migrate"
	"github.com/shivemn/piegen/gateway/internal/pipeline"
	"github.com/shivemn/piegen/gateway/internal/policy"
	"github.com/shivemn/piegen/gateway/internal/risk"
	"github.com/shivemn/piegen/gateway/internal/store"
)

func main() {
	n := flag.Int("n", 5000, "payments to decide")
	warmup := flag.Int("warmup", 500, "payments to decide first, not measured")
	usePG := flag.Bool("postgres", false, "record decisions in Postgres (PIEGEN_DATABASE_URL)")
	readme := flag.String("readme", "", "write the results table into this README, between the bench markers")
	flag.Parse()
	if err := run(*n, *warmup, *usePG, *readme); err != nil {
		fmt.Fprintln(os.Stderr, "piegen-bench:", err)
		os.Exit(1)
	}
}

func run(n, warmup int, usePG bool, readme string) error {
	ctx := context.Background()
	opt, err := redis.ParseURL(envOr("PIEGEN_REDIS_URL", "redis://localhost:6379/15"))
	if err != nil {
		return err
	}
	rdb := redis.NewClient(opt)
	defer rdb.Close()
	if err := rdb.FlushDB(ctx).Err(); err != nil {
		return fmt.Errorf("redis: %w", err)
	}
	engine, err := policy.New(ctx)
	if err != nil {
		return err
	}

	now := time.Now()
	mandate := domain.Mandate{
		ID: "man_bench", Version: 1, UserID: "usr_bench", AgentID: "agt_bench", Purpose: "benchmark",
		TotalCap: budget.MaxAmount, PerTxnCap: domain.Rupees(800), ApprovalThreshold: domain.Rupees(500),
		AllowedPayees: []string{"grocer@okaxis"}, ValidFrom: now.Add(-time.Hour), ValidUntil: now.Add(24 * time.Hour),
		Status: domain.MandateActive,
	}
	agent := domain.Agent{ID: "agt_bench", Status: domain.AgentActive}
	p := &pipeline.Pipeline{
		Agents: fixed{agent: agent}, Mandates: fixed{mandate: mandate}, Policy: engine,
		Budget: budget.New(rdb, budget.Config{RateLimit: 1 << 30}),
		Risk:   riskScorer(rdb), Recorder: &memRecorder{},
	}
	newIntent := func(i int) (intents.Record, error) {
		in, err := domain.NewIntent(fmt.Sprintf("int_bench%015d", i), agent.ID, mandate.ID, fmt.Sprint("k", i),
			"grocer@okaxis", "", "bench", domain.Rupees(int64(100+i%300)), time.Now())
		return intents.Record{Intent: in, MandateVersion: 1}, err
	}

	where := "decisions kept in memory"
	if usePG {
		conn, cleanup, err := postgres(ctx, mandate)
		if err != nil {
			return err
		}
		defer cleanup()
		p.Agents, p.Mandates, p.Recorder = store.Agents{DB: conn}, store.Mandates{DB: conn}, store.Decisions{DB: conn}
		svc := &intents.Service{Store: store.Intents{DB: conn}}
		newIntent = func(i int) (intents.Record, error) {
			rec, _, err := svc.Create(ctx, agent.ID, intents.Request{MandateID: mandate.ID, PayeeVPA: "grocer@okaxis",
				AmountPaise: int64(10000 + i%30000), IdempotencyKey: fmt.Sprint("k", i)})
			return rec, err
		}
		where = "each decision recorded in Postgres"
	}

	steps := map[string][]time.Duration{}
	var order []string
	for i := range warmup + n {
		rec, err := newIntent(i)
		if err != nil {
			return err
		}
		t0 := time.Now()
		res, err := p.Decide(ctx, rec)
		total := time.Since(t0)
		if err != nil {
			return err
		}
		if i < warmup {
			continue
		}
		for _, s := range res.Spans {
			if _, ok := steps[s.Name]; !ok {
				order = append(order, s.Name)
			}
			steps[s.Name] = append(steps[s.Name], s.Dur)
		}
		steps["whole decision"] = append(steps["whole decision"], total)
	}
	order = append(order, "whole decision")

	var b strings.Builder
	fmt.Fprintf(&b, "Decision latency over %d payments (after %d warm-up), %s; Redis and Postgres on the same machine.\n", n, warmup, where)
	fmt.Fprintf(&b, "Measured %s with %s on %s/%s, %d CPUs.\n\n", time.Now().Format("2 Jan 2006"), runtime.Version(), runtime.GOOS, runtime.GOARCH, runtime.NumCPU())
	b.WriteString("| Step | p50 | p95 | p99 |\n| --- | --- | --- | --- |\n")
	for _, name := range order {
		d := steps[name]
		slices.Sort(d)
		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", name, ms(pct(d, 50)), ms(pct(d, 95)), ms(pct(d, 99)))
	}

	// Per-step percentiles need a clock finer than the step. On Windows Go's
	// clock moves in timer ticks (often 0.5 to 1 ms), so steps shorter than a
	// tick read as 0 or one tick. Timing many runs back to back and dividing
	// gives a true average on any clock.
	res := clockResolution()
	means, err := batched(ctx, p, mandate, agent, warmup+n)
	if err != nil {
		return err
	}
	fmt.Fprintf(&b, "\nThis machine's clock moves in steps of about %s", ms3(res))
	if res > 50*time.Microsecond {
		b.WriteString(", so the per-step percentiles above for steps shorter than that are not reliable")
	}
	b.WriteString(". Averages from timing 2,000 runs back to back:\n\n| Step | mean |\n| --- | --- |\n")
	for _, m := range means {
		fmt.Fprintf(&b, "| %s | %s |\n", m.name, ms3(m.mean))
	}
	fmt.Print(b.String())

	if readme != "" {
		return writeReadme(readme, b.String())
	}
	return nil
}

const startMark, endMark = "<!-- bench:start -->", "<!-- bench:end -->"

// writeReadme replaces the text between the bench markers.
func writeReadme(path, table string) error {
	doc, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	i, j := bytes.Index(doc, []byte(startMark)), bytes.Index(doc, []byte(endMark))
	if i < 0 || j < i {
		return fmt.Errorf("%s has no %s ... %s section", path, startMark, endMark)
	}
	out := slices.Concat(doc[:i+len(startMark)], []byte("\n"+table), doc[j:])
	return os.WriteFile(path, out, 0o644)
}

// postgres migrates an empty database, seeds the agent and mandate, and
// returns a cleanup that rolls everything back.
func postgres(ctx context.Context, m domain.Mandate) (*sql.DB, func(), error) {
	url := os.Getenv("PIEGEN_DATABASE_URL")
	if url == "" {
		return nil, nil, fmt.Errorf("-postgres needs PIEGEN_DATABASE_URL")
	}
	conn, err := sql.Open("pgx", url)
	if err != nil {
		return nil, nil, err
	}
	ms, err := migrate.ParseMigrations(db.Migrations, "migrations")
	if err != nil {
		return nil, nil, err
	}
	if _, err := migrate.Migrate(ctx, conn, ms); err != nil {
		return nil, nil, err
	}
	cleanup := func() {
		_, _ = migrate.Rollback(context.Background(), conn, ms, len(ms))
		conn.Close()
	}
	_, err = conn.ExecContext(ctx, `
		INSERT INTO users (id, name, public_key) VALUES ('usr_bench', 'bench', decode(repeat('11', 32), 'hex'));
		INSERT INTO agents (id, user_id, name, public_key) VALUES ('agt_bench', 'usr_bench', 'bench', decode(repeat('22', 32), 'hex'));`)
	if err == nil {
		_, err = conn.ExecContext(ctx, `INSERT INTO mandates (id, version, user_id, agent_id, purpose, total_cap_paise,
			per_txn_cap_paise, approval_threshold_paise, allowed_payees, valid_from, valid_until, signature)
			VALUES ($1, 1, 'usr_bench', 'agt_bench', 'benchmark', $2, $3, $4, '{grocer@okaxis}', $5, $6, decode(repeat('33', 64), 'hex'))`,
			m.ID, int64(budget.MaxAmount), int64(m.PerTxnCap), int64(m.ApprovalThreshold), m.ValidFrom, m.ValidUntil)
	}
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return conn, cleanup, nil
}

// clockResolution is the smallest step time.Now takes on this machine.
func clockResolution() time.Duration {
	best := time.Hour
	for range 200 {
		t0 := time.Now()
		t1 := time.Now()
		for t1.Equal(t0) {
			t1 = time.Now()
		}
		best = min(best, t1.Sub(t0))
	}
	return best
}

type mean struct {
	name string
	mean time.Duration
}

// batched times each sub-millisecond step on its own, 2,000 runs at a time.
func batched(ctx context.Context, p *pipeline.Pipeline, m domain.Mandate, a domain.Agent, offset int) ([]mean, error) {
	const runs = 2000
	in := domain.Intent{ID: "int_bench_batch", AgentID: a.ID, MandateID: m.ID, PayeeVPA: "grocer@okaxis", Amount: domain.Rupees(250)}
	var out []mean
	timeIt := func(name string, f func(i int) error) error {
		t0 := time.Now()
		for i := range runs {
			if err := f(i); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
		out = append(out, mean{name, time.Since(t0) / runs})
		return nil
	}
	err := timeIt("policy", func(int) error {
		_, err := p.Policy.Decide(ctx, policy.Input{Now: time.Now(), Agent: a, Mandate: m, Payment: in})
		return err
	})
	if err == nil {
		err = timeIt("budget hold", func(i int) error {
			id := fmt.Sprintf("int_batch%09d", offset+i)
			_, err := p.Budget.Reserve(ctx, budget.Hold{AgentID: a.ID, IdempotencyKey: id, MandateID: m.ID,
				IntentID: id, Amount: in.Amount, Cap: m.TotalCap})
			return err
		})
	}
	if err == nil {
		err = timeIt("risk score", func(i int) error {
			x := in
			x.ID = fmt.Sprintf("int_batch%09d", offset+i)
			_, err := p.Risk.Score(ctx, risk.Input{Now: time.Now(), Agent: a, Mandate: m, Payment: x})
			return err
		})
	}
	return out, err
}

func ms3(d time.Duration) string {
	if d < time.Millisecond {
		return fmt.Sprintf("%.1f µs", float64(d.Nanoseconds())/1000)
	}
	return ms(d)
}

func pct(sorted []time.Duration, p int) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[min(len(sorted)-1, len(sorted)*p/100)]
}

func ms(d time.Duration) string { return fmt.Sprintf("%.3f ms", float64(d.Microseconds())/1000) }

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// fixed serves one agent and one mandate.
type fixed struct {
	agent   domain.Agent
	mandate domain.Mandate
}

func (f fixed) Agent(context.Context, string) (domain.Agent, error) { return f.agent, nil }
func (f fixed) Version(context.Context, string, int) (domain.Mandate, error) {
	return f.mandate, nil
}

// memRecorder keeps decisions in memory.
type memRecorder struct{ m sync.Map }

func (r *memRecorder) Record(_ context.Context, rec intents.Record, d domain.Decision) (intents.Record, domain.Decision, bool, error) {
	if old, loaded := r.m.LoadOrStore(rec.ID, d); loaded {
		return rec, old.(domain.Decision), false, nil
	}
	rec.State = d.NextState()
	return rec, d, true, nil
}

func (r *memRecorder) Decision(_ context.Context, id string) (domain.Decision, error) {
	if d, ok := r.m.Load(id); ok {
		return d.(domain.Decision), nil
	}
	return domain.Decision{}, pipeline.ErrNoDecision
}

// riskScorer is the gateway's: the model, with the rules for reasons.
func riskScorer(rdb *redis.Client) risk.Scorer {
	features := risk.RedisFeatures{Client: rdb}
	trees, err := risk.LoadModel()
	if err != nil {
		fmt.Fprintln(os.Stderr, "risk model:", err, "- measuring with the rules alone")
		return risk.Rules{Store: features}
	}
	return risk.Model{Store: features, Trees: trees}
}
