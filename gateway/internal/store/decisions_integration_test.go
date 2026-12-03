//go:build integration

package store

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/shivemn/piegen/gateway/internal/budget"
	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/intents"
	"github.com/shivemn/piegen/gateway/internal/migrate"
	"github.com/shivemn/piegen/gateway/internal/pipeline"
	"github.com/shivemn/piegen/gateway/internal/policy"
	"github.com/shivemn/piegen/gateway/internal/risk"
)

// freshDB migrates an empty database and seeds usr_1, agt_1 and mandate
// man_1 v1: ₹2,000 total, ₹800 a payment, approval above ₹500, dairy@ybl.
func freshDB(t *testing.T) *sql.DB {
	t.Helper()
	ctx := context.Background()
	conn, ms := openTestDB(t), migrations(t)
	if _, err := migrate.Migrate(ctx, conn, ms); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = migrate.Rollback(context.Background(), conn, ms, len(ms)) })
	mustExec(t, conn, `INSERT INTO users (id, name, public_key) VALUES ('usr_1', 'Shi', decode(repeat('11', 32), 'hex'))`)
	mustExec(t, conn, `INSERT INTO agents (id, user_id, name, public_key) VALUES ('agt_1', 'usr_1', 'shopper', decode(repeat('22', 32), 'hex'))`)
	mustExec(t, conn, `INSERT INTO mandates (id, version, user_id, agent_id, purpose, total_cap_paise, per_txn_cap_paise,
		approval_threshold_paise, allowed_payees, valid_from, valid_until, signature)
		VALUES ('man_1', 1, 'usr_1', 'agt_1', 'groceries', 200000, 80000, 50000, '{dairy@ybl}',
		now() - interval '1 hour', now() + interval '7 days', decode(repeat('33', 64), 'hex'))`)
	return conn
}

func newIntent(t *testing.T, conn *sql.DB, key, payee string, paise int64) intents.Record {
	t.Helper()
	svc := &intents.Service{Store: Intents{DB: conn}}
	rec, _, err := svc.Create(context.Background(), "agt_1", intents.Request{
		MandateID: "man_1", PayeeVPA: payee, AmountPaise: paise, IdempotencyKey: key,
	})
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestRecordDecisionOnce(t *testing.T) {
	ctx := context.Background()
	conn := freshDB(t)
	rec := newIntent(t, conn, "k1", "dairy@ybl", 12000)
	d := domain.Decision{IntentID: rec.ID, Verdict: domain.VerdictAllow, PolicyVersion: "abc", ModelVersion: "none",
		Latency: 850 * time.Microsecond, DecidedAt: time.Now().UTC().Truncate(time.Microsecond)}

	var fresh atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			after, got, ok, err := Decisions{DB: conn}.Record(ctx, rec, d)
			if err != nil {
				t.Error(err)
				return
			}
			if ok {
				fresh.Add(1)
			}
			if after.State != domain.StateAuthorised || got.Verdict != domain.VerdictAllow {
				t.Errorf("after %s, verdict %s", after.State, got.Verdict)
			}
		}()
	}
	wg.Wait()
	if fresh.Load() != 1 {
		t.Fatalf("%d fresh records, want 1", fresh.Load())
	}
	got, err := Decisions{DB: conn}.Decision(ctx, rec.ID)
	if err != nil || got.Latency != 850*time.Microsecond || !got.DecidedAt.Equal(d.DecidedAt) || got.PolicyVersion != "abc" {
		t.Fatalf("stored %+v %v", got, err)
	}
	if _, err := (Decisions{DB: conn}).Decision(ctx, "int_missing"); err != pipeline.ErrNoDecision {
		t.Fatalf("missing: %v", err)
	}
}

func TestDenyIsLedgered(t *testing.T) {
	ctx := context.Background()
	conn := freshDB(t)
	rec := newIntent(t, conn, "k1", "refund@scam", 12000)
	d := domain.Decision{IntentID: rec.ID, Verdict: domain.VerdictDeny, Reasons: []domain.Reason{domain.ReasonPayeeNotInMandate},
		PolicyVersion: "abc", ModelVersion: "skipped", DecidedAt: time.Now()}
	if _, _, _, err := (Decisions{DB: conn}).Record(ctx, rec, d); err != nil {
		t.Fatal(err)
	}
	var n int
	var event string
	if err := conn.QueryRow(`SELECT count(*), max(event) FROM ledger WHERE intent_id = $1`, rec.ID).Scan(&n, &event); err != nil {
		t.Fatal(err)
	}
	if n != 1 || event != "denied" {
		t.Fatalf("ledger rows %d, event %q", n, event)
	}
	if _, ok, err := LedgerFirstBrokenSeq(ctx, conn); err != nil || !ok {
		t.Fatalf("chain ok %v err %v", ok, err)
	}
	var topics int
	conn.QueryRow(`SELECT count(*) FROM outbox WHERE topic = 'piegen.intent.decided'`).Scan(&topics)
	if topics != 1 {
		t.Fatalf("%d decided events", topics)
	}
}

// The full pipeline against Postgres: real policy, real stores, Redis budget.
func TestPipelineOnPostgres(t *testing.T) {
	ctx := context.Background()
	conn := freshDB(t)
	engine, err := policy.New(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rdb := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	defer rdb.Close()
	p := &pipeline.Pipeline{
		Agents: Agents{DB: conn}, Mandates: Mandates{DB: conn}, Policy: engine,
		Budget: budget.New(rdb, budget.Config{}), Risk: risk.None{}, Recorder: Decisions{DB: conn},
	}

	cases := []struct {
		payee string
		paise int64
		want  domain.State
	}{
		{"dairy@ybl", 45000, domain.StateAuthorised},
		{"dairy@ybl", 60000, domain.StatePendingApproval},
		{"refund@scam", 1000, domain.StateDenied},
		{"dairy@ybl", 90000, domain.StateDenied},          // over the per-payment cap
		{"dairy@ybl", 80000, domain.StatePendingApproval}, // 450 + 600 + 800 held
		{"dairy@ybl", 50000, domain.StateDenied},          // 1,850 + 500 > 2,000
	}
	for i, c := range cases {
		rec := newIntent(t, conn, fmt.Sprint("k", i), c.payee, c.paise)
		res, err := p.Decide(ctx, rec)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := Intents{DB: conn}.Get(ctx, rec.ID)
		if res.Record.State != c.want || got.State != c.want {
			t.Fatalf("case %d: result %s, stored %s, want %s (%v)", i, res.Record.State, got.State, c.want, res.Decision.Reasons)
		}
	}
	if _, ok, err := LedgerFirstBrokenSeq(ctx, conn); err != nil || !ok {
		t.Fatalf("chain ok %v err %v", ok, err)
	}
}
