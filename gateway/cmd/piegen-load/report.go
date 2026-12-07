package main

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/shivemn/piegen/gateway/internal/budget"
	"github.com/shivemn/piegen/gateway/internal/domain"
)

// K6 is what loadtest/pay.js writes at the end of a run.
type K6 struct {
	Version string             `json:"k6_version"`
	Groups  map[string]K6Group `json:"groups"` // steady, burst
}

// K6Group is one scenario's requests as k6 saw them.
type K6Group struct {
	Requests float64 `json:"requests"`
	Rate     float64 `json:"rate"` // requests a second over the scenario
	Failed   float64 `json:"failed"`
	Dropped  float64 `json:"dropped"` // iterations k6 couldn't start in time
	P50      float64 `json:"p50_ms"`
	P95      float64 `json:"p95_ms"`
	P99      float64 `json:"p99_ms"`
	Max      float64 `json:"max_ms"`
	// Allowed payments only: they also wait for the rail to accept them.
	AllowedP50 float64 `json:"allowed_p50_ms"`
	AllowedP99 float64 `json:"allowed_p99_ms"`
}

// MandateResult is one mandate's books after the run.
type MandateResult struct {
	ID           string         `json:"id"`
	Group        string         `json:"group"`
	CapPaise     int64          `json:"cap_paise"`
	AskPaise     int64          `json:"ask_paise"`
	Requests     int            `json:"requests"`
	Payments     int            `json:"payments"`      // intents recorded
	States       map[string]int `json:"states"`        // payments by final state
	SettledPaise int64          `json:"settled_paise"` // Postgres
	HeldPaise    int64          `json:"held_paise"`    // Postgres: waiting for approval
	RedisSpent   int64          `json:"redis_spent_paise"`
	RedisHeld    int64          `json:"redis_held_paise"`
	Problems     []string       `json:"problems,omitempty"`
}

// Results is the whole run, as written to loadtest/results.json.
type Results struct {
	Run          string                `json:"run"`
	At           time.Time             `json:"at"`
	Rate         int                   `json:"target_rate"`
	Duration     int                   `json:"duration_s"`
	K6           K6                    `json:"k6"`
	DecisionP50  float64               `json:"decision_p50_ms"` // the gateway's own histogram
	DecisionP99  float64               `json:"decision_p99_ms"`
	Verdicts     map[string]int        `json:"verdicts"`
	States       map[string]int        `json:"states"`
	Overspent    int                   `json:"mandates_overspent"`
	Mismatched   int                   `json:"mandates_mismatched"`
	MaxBurstUsed float64               `json:"max_burst_cap_used"` // the fullest burst mandate, as a share of its cap
	Mandates     []MandateResult       `json:"mandates"`
	Groups       map[string]GroupTotal `json:"group_totals"`
	Failed       bool                  `json:"failed"`
	Why          []string              `json:"why,omitempty"`
}

// GroupTotal sums a group's mandates.
type GroupTotal struct {
	Mandates     int   `json:"mandates"`
	Requests     int   `json:"requests"`
	Payments     int   `json:"payments"`
	CapPaise     int64 `json:"cap_paise"`
	AskPaise     int64 `json:"ask_paise"`
	SettledPaise int64 `json:"settled_paise"`
}

var inFlight = []string{"received", "pending_check", "authorised", "submitted"}

func reportCmd(args []string) (bool, error) {
	fs := flag.NewFlagSet("report", flag.ExitOnError)
	dbURL := fs.String("db", os.Getenv("PIEGEN_DATABASE_URL"), "Postgres URL")
	redisURL := fs.String("redis", os.Getenv("PIEGEN_REDIS_URL"), "Redis URL")
	metricsURL := fs.String("metrics", "http://127.0.0.1:9464/metrics", "the gateway's metrics URL")
	planFile := fs.String("plan", "loadtest/run/plan.json", "plan.json from prep")
	k6File := fs.String("k6", "loadtest/run/k6.json", "k6.json from pay.js")
	out := fs.String("out", "loadtest/results.md", "results page (results.json is written next to it)")
	readme := fs.String("readme", "", "README to update between <!-- loadtest:start --> and <!-- loadtest:end -->")
	wait := fs.Duration("wait", 2*time.Minute, "how long to wait for payments in flight")
	_ = fs.Parse(args)

	var plan Plan
	if err := readJSON(*planFile, &plan); err != nil {
		return false, err
	}
	var k6 K6
	if err := readJSON(*k6File, &k6); err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), *wait+time.Minute)
	defer cancel()
	db, err := sql.Open("pgx", *dbURL)
	if err != nil {
		return false, err
	}
	defer db.Close()
	opt, err := redis.ParseURL(*redisURL)
	if err != nil {
		return false, err
	}
	rdb := redis.NewClient(opt)
	defer rdb.Close()
	budgets := budget.New(rdb, budget.Config{})

	ids := make([]string, len(plan.Mandates))
	for i, m := range plan.Mandates {
		ids[i] = m.ID
	}

	// Wait for the rail to answer every payment.
	deadline := time.Now().Add(*wait)
	for {
		var n int
		err := db.QueryRowContext(ctx, `SELECT count(*) FROM payment_intents WHERE mandate_id = ANY($1) AND state = ANY($2)`,
			ids, inFlight).Scan(&n)
		if err != nil {
			return false, err
		}
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			return false, fmt.Errorf("%d payments still in flight after %s", n, *wait)
		}
		time.Sleep(500 * time.Millisecond)
	}

	res := Results{Run: plan.Run, At: time.Now().UTC(), Rate: plan.Rate, Duration: plan.Duration, K6: k6,
		Verdicts: map[string]int{}, States: map[string]int{}, Groups: map[string]GroupTotal{}}

	rows, err := db.QueryContext(ctx, `SELECT i.mandate_id, i.state, count(*), COALESCE(sum(i.amount_paise), 0)
		FROM payment_intents i WHERE i.mandate_id = ANY($1) GROUP BY 1, 2`, ids)
	if err != nil {
		return false, err
	}
	type agg struct {
		n     int
		paise int64
	}
	byMandate := map[string]map[string]agg{}
	for rows.Next() {
		var m, st string
		var a agg
		if err := rows.Scan(&m, &st, &a.n, &a.paise); err != nil {
			return false, err
		}
		if byMandate[m] == nil {
			byMandate[m] = map[string]agg{}
		}
		byMandate[m][st] = a
		res.States[st] += a.n
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	rows.Close()

	vrows, err := db.QueryContext(ctx, `SELECT d.verdict, count(*) FROM decisions d JOIN payment_intents i ON i.id = d.intent_id
		WHERE i.mandate_id = ANY($1) GROUP BY 1`, ids)
	if err != nil {
		return false, err
	}
	for vrows.Next() {
		var v string
		var n int
		if err := vrows.Scan(&v, &n); err != nil {
			return false, err
		}
		res.Verdicts[v] = n
	}
	vrows.Close()

	for _, pm := range plan.Mandates {
		mr := MandateResult{ID: pm.ID, Group: pm.Group, CapPaise: pm.CapPaise, AskPaise: pm.AskPaise, Requests: pm.Requests, States: map[string]int{}}
		for st, a := range byMandate[pm.ID] {
			mr.States[st] = a.n
			mr.Payments += a.n
			switch st {
			case "settled":
				mr.SettledPaise += a.paise
			case "pending_approval":
				mr.HeldPaise += a.paise
			}
		}
		spent, held, err := budgets.State(ctx, pm.ID)
		if err != nil {
			return false, err
		}
		mr.RedisSpent, mr.RedisHeld = int64(spent), int64(held)
		if mr.SettledPaise+mr.HeldPaise > mr.CapPaise {
			mr.Problems = append(mr.Problems, fmt.Sprintf("settled %s + waiting %s is over the %s cap",
				domain.Money(mr.SettledPaise), domain.Money(mr.HeldPaise), domain.Money(mr.CapPaise)))
			res.Overspent++
		}
		if mr.RedisSpent+mr.RedisHeld > mr.CapPaise {
			mr.Problems = append(mr.Problems, fmt.Sprintf("the budget shows %s spent + %s held, over the cap",
				domain.Money(mr.RedisSpent), domain.Money(mr.RedisHeld)))
			if mr.SettledPaise+mr.HeldPaise <= mr.CapPaise {
				res.Overspent++
			}
		}
		if mr.RedisSpent != mr.SettledPaise || mr.RedisHeld != mr.HeldPaise {
			mr.Problems = append(mr.Problems, fmt.Sprintf("the budget (%s spent, %s held) disagrees with Postgres (%s settled, %s waiting)",
				domain.Money(mr.RedisSpent), domain.Money(mr.RedisHeld), domain.Money(mr.SettledPaise), domain.Money(mr.HeldPaise)))
			res.Mismatched++
		}
		if pm.Group == "burst" && mr.CapPaise > 0 {
			res.MaxBurstUsed = math.Max(res.MaxBurstUsed, float64(mr.SettledPaise+mr.HeldPaise)/float64(mr.CapPaise))
		}
		g := res.Groups[pm.Group]
		g.Mandates++
		g.Requests += mr.Requests
		g.Payments += mr.Payments
		g.CapPaise += mr.CapPaise
		g.AskPaise += mr.AskPaise
		g.SettledPaise += mr.SettledPaise
		res.Groups[pm.Group] = g
		res.Mandates = append(res.Mandates, mr)
	}

	if res.DecisionP50, res.DecisionP99, err = decisionQuantiles(ctx, *metricsURL); err != nil {
		fmt.Fprintln(os.Stderr, "piegen-load: decision latency unavailable:", err)
	}

	// What fails the run.
	if res.Overspent > 0 {
		res.Why = append(res.Why, fmt.Sprintf("%d mandates overspent", res.Overspent))
	}
	if res.Mismatched > 0 {
		res.Why = append(res.Why, fmt.Sprintf("%d mandates' budgets disagree with Postgres", res.Mismatched))
	}
	var sent, failed float64
	for _, g := range k6.Groups {
		sent += g.Requests
		failed += g.Failed
	}
	if sent == 0 || failed/sent > 0.001 {
		res.Why = append(res.Why, fmt.Sprintf("%.0f of %.0f requests failed", failed, sent))
	}
	var recorded int
	for _, g := range res.Groups {
		recorded += g.Payments
	}
	if float64(recorded) != sent-failed {
		res.Why = append(res.Why, fmt.Sprintf("k6 got %.0f answers but the gateway recorded %d payments", sent-failed, recorded))
	}
	res.Failed = len(res.Why) > 0

	if err := writeResults(res, *out, *readme); err != nil {
		return false, err
	}
	fmt.Print(summary(res))
	return res.Failed, nil
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

var bucketLine = regexp.MustCompile(`^piegen_decision_seconds_bucket\{.*le="([^"]+)"\} (\S+)$`)

// decisionQuantiles reads the gateway's decision histogram (all verdicts
// together) and estimates p50 and p99 the way Prometheus does.
func decisionQuantiles(ctx context.Context, url string) (p50, p99 float64, err error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close()
	counts := map[float64]float64{}
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		m := bucketLine.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		le, _ := strconv.ParseFloat(m[1], 64)
		if m[1] == "+Inf" {
			le = math.Inf(1)
		}
		v, _ := strconv.ParseFloat(m[2], 64)
		counts[le] += v
	}
	if len(counts) == 0 {
		return 0, 0, fmt.Errorf("no piegen_decision_seconds at %s", url)
	}
	les := make([]float64, 0, len(counts))
	for le := range counts {
		les = append(les, le)
	}
	sort.Float64s(les)
	q := func(p float64) float64 {
		total := counts[les[len(les)-1]]
		rank := p * total
		prevLE, prevC := 0.0, 0.0
		for _, le := range les {
			c := counts[le]
			if c >= rank {
				if math.IsInf(le, 1) {
					return prevLE * 1000
				}
				if c == prevC {
					return le * 1000
				}
				return (prevLE + (le-prevLE)*(rank-prevC)/(c-prevC)) * 1000
			}
			prevLE, prevC = le, c
		}
		return prevLE * 1000
	}
	return q(0.5), q(0.99), nil
}

func inr(p int64) string { return domain.Money(p).String() }

func summary(r Results) string {
	var b strings.Builder
	s, bu := r.K6.Groups["steady"], r.K6.Groups["burst"]
	fmt.Fprintf(&b, "steady: %.0f requests at %.0f/s; p50 %.1f ms, p95 %.1f ms, p99 %.1f ms; %.0f failed, %.0f dropped\n",
		s.Requests, s.Rate, s.P50, s.P95, s.P99, s.Failed, s.Dropped)
	fmt.Fprintf(&b, "burst: %.0f requests; p99 %.1f ms; %.0f failed\n", bu.Requests, bu.P99, bu.Failed)
	fmt.Fprintf(&b, "decision (gateway): p50 %.2f ms, p99 %.2f ms\n", r.DecisionP50, r.DecisionP99)
	fmt.Fprintf(&b, "mandates: %d, overspent %d, budget disagreeing with Postgres %d; fullest burst mandate %.0f%% of its cap\n",
		len(r.Mandates), r.Overspent, r.Mismatched, r.MaxBurstUsed*100)
	if r.Failed {
		fmt.Fprintf(&b, "FAILED: %s\n", strings.Join(r.Why, "; "))
	}
	return b.String()
}
