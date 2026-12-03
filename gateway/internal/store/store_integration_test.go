//go:build integration

// Run with a real, empty Postgres:
//
//	PIEGEN_TEST_DATABASE_URL=postgres://piegen:piegen@localhost:5432/piegen_test?sslmode=disable \
//	  go test -tags integration ./gateway/internal/...
package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/shivemn/piegen/gateway/db"
	"github.com/shivemn/piegen/gateway/internal/auth"
	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/intents"
	"github.com/shivemn/piegen/gateway/internal/mandates"
	"github.com/shivemn/piegen/gateway/internal/migrate"
)

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	url := os.Getenv("PIEGEN_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PIEGEN_TEST_DATABASE_URL not set")
	}
	conn, err := sql.Open("pgx", url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func migrations(t *testing.T) []migrate.Migration {
	t.Helper()
	ms, err := migrate.ParseMigrations(db.Migrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	return ms
}

func TestMigrateUpDownUp(t *testing.T) {
	ctx := context.Background()
	conn, ms := openTestDB(t), migrations(t)

	if _, err := migrate.Migrate(ctx, conn, ms); err != nil {
		t.Fatalf("up: %v", err)
	}
	if again, err := migrate.Migrate(ctx, conn, ms); err != nil || len(again) != 0 {
		t.Fatalf("second up should do nothing: %v %v", again, err)
	}
	if _, err := migrate.Rollback(ctx, conn, ms, len(ms)); err != nil {
		t.Fatalf("down: %v", err)
	}
	var tables int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM pg_tables WHERE schemaname = 'public' AND tablename <> 'schema_migrations'`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 0 {
		t.Fatalf("%d tables left after rolling back", tables)
	}
	if _, err := migrate.Migrate(ctx, conn, ms); err != nil {
		t.Fatalf("up after down: %v", err)
	}
}

// Many writers at once still produce one unbroken chain.
func TestAppendLedgerConcurrently(t *testing.T) {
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
		VALUES ('man_1', 1, 'usr_1', 'agt_1', 'groceries', 200000, 80000, 50000, '{grocer@okaxis}',
		now(), now() + interval '7 days', decode(repeat('33', 64), 'hex'))`)

	const writers = 20
	for i := range writers {
		mustExec(t, conn, fmt.Sprintf(`INSERT INTO payment_intents (id, agent_id, mandate_id, mandate_version, idempotency_key, payee_vpa, amount_paise)
			VALUES ('int_%d', 'agt_1', 'man_1', 1, 'k-%d', 'grocer@okaxis', 100)`, i, i))
	}

	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for i := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tx, err := conn.BeginTx(ctx, nil)
			if err != nil {
				errs <- err
				return
			}
			if _, err := AppendLedger(ctx, tx, fmt.Sprintf("int_%d", i), domain.EventSettled, []byte(`{}`), time.Now()); err != nil {
				_ = tx.Rollback()
				errs <- err
				return
			}
			errs <- tx.Commit()
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}

	if seq, ok, err := LedgerFirstBrokenSeq(ctx, conn); err != nil || !ok {
		t.Fatalf("chain broken at %d: %v", seq, err)
	}
	var n int
	if err := conn.QueryRowContext(ctx, `SELECT max(seq) FROM ledger`).Scan(&n); err != nil || n != writers {
		t.Fatalf("max seq = %d, want %d (%v)", n, writers, err)
	}
}

func mustExec(t *testing.T, conn *sql.DB, q string) {
	t.Helper()
	if _, err := conn.Exec(q); err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
}

func TestKeysLookup(t *testing.T) {
	ctx := context.Background()
	conn, ms := openTestDB(t), migrations(t)
	if _, err := migrate.Migrate(ctx, conn, ms); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = migrate.Rollback(context.Background(), conn, ms, len(ms)) })

	mustExec(t, conn, `INSERT INTO users (id, name, public_key) VALUES ('usr_1', 'Shi', decode(repeat('11', 32), 'hex'))`)
	mustExec(t, conn, `INSERT INTO agents (id, user_id, name, public_key) VALUES ('agt_1', 'usr_1', 'shopper', decode(repeat('22', 32), 'hex'))`)
	mustExec(t, conn, `INSERT INTO agents (id, user_id, name, public_key, status) VALUES ('agt_2', 'usr_1', 'old', decode(repeat('33', 32), 'hex'), 'revoked')`)

	k := Keys{DB: conn}
	if p, err := k.LookupKey(ctx, "agt_1"); err != nil || p.UserID != "usr_1" || p.Revoked || p.PublicKey[0] != 0x22 {
		t.Fatalf("agent: %+v %v", p, err)
	}
	if p, err := k.LookupKey(ctx, "agt_2"); err != nil || !p.Revoked {
		t.Fatalf("revoked agent: %+v %v", p, err)
	}
	if p, err := k.LookupKey(ctx, "usr_1"); err != nil || p.Kind != auth.KindUser || p.PublicKey[0] != 0x11 {
		t.Fatalf("user: %+v %v", p, err)
	}
	if _, err := k.LookupKey(ctx, "agt_ghost"); err != auth.ErrUnknownKey {
		t.Fatalf("unknown: %v", err)
	}
}

func TestMandatesStore(t *testing.T) {
	ctx := context.Background()
	conn, ms := openTestDB(t), migrations(t)
	if _, err := migrate.Migrate(ctx, conn, ms); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = migrate.Rollback(context.Background(), conn, ms, len(ms)) })
	mustExec(t, conn, `INSERT INTO users (id, name, public_key) VALUES ('usr_1', 'Shi', decode(repeat('11', 32), 'hex'))`)
	mustExec(t, conn, `INSERT INTO agents (id, user_id, name, public_key) VALUES ('agt_1', 'usr_1', 'shopper', decode(repeat('22', 32), 'hex'))`)

	st := Mandates{DB: conn}
	from := time.Now().UTC().Truncate(time.Second)
	m := domain.Mandate{
		ID: "man_store01", Version: 1, UserID: "usr_1", AgentID: "agt_1", Purpose: "groceries",
		TotalCap: 200000, PerTxnCap: 80000, ApprovalThreshold: 50000,
		AllowedPayees: []string{"grocer@okaxis", "o'brien@ybl"}, AllowedCategories: nil,
		ValidFrom: from, ValidUntil: from.Add(48 * time.Hour), Signature: make([]byte, 64), Status: domain.MandateActive,
	}
	if err := st.Create(ctx, m); err != nil {
		t.Fatal(err)
	}
	if err := st.Create(ctx, m); err != mandates.ErrVersion {
		t.Fatalf("duplicate create: %v", err)
	}
	got, err := st.Latest(ctx, "man_store01")
	if err != nil || len(got.AllowedPayees) != 2 || got.AllowedPayees[1] != "o'brien@ybl" || len(got.AllowedCategories) != 0 ||
		!got.ValidUntil.Equal(m.ValidUntil) || got.TotalCap != 200000 {
		t.Fatalf("round trip: %+v %v", got, err)
	}

	next := m
	next.Version, next.TotalCap = 2, 300000
	if err := st.Supersede(ctx, next); err != nil {
		t.Fatal(err)
	}
	if err := st.Supersede(ctx, next); err != mandates.ErrVersion {
		t.Fatalf("superseding twice: %v", err)
	}
	if got, _ := st.Latest(ctx, "man_store01"); got.Version != 2 || got.Status != domain.MandateActive {
		t.Fatalf("latest after supersede: %+v", got)
	}
	if ok, err := st.SetStatus(ctx, "man_store01", 2, domain.MandateActive, domain.MandateRevoked); !ok || err != nil {
		t.Fatalf("revoke: %v %v", ok, err)
	}
	if ok, _ := st.SetStatus(ctx, "man_store01", 2, domain.MandateActive, domain.MandateRevoked); ok {
		t.Fatal("revoking twice must report false")
	}
	if owner, err := st.AgentOwner(ctx, "agt_1"); owner != "usr_1" || err != nil {
		t.Fatalf("owner: %q %v", owner, err)
	}
	if _, err := st.Latest(ctx, "man_nope00"); err != mandates.ErrNotFound {
		t.Fatalf("missing: %v", err)
	}
}

// Task 15 against the real unique constraint: 50 parallel retries, one payment, one event.
func TestIntentsIdempotentUnderConcurrency(t *testing.T) {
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
		now(), now() + interval '7 days', decode(repeat('33', 64), 'hex'))`)

	svc := &intents.Service{Store: Intents{DB: conn}}
	req := intents.Request{MandateID: "man_1", PayeeVPA: "dairy@ybl", Category: "groceries", AmountPaise: 12000, Purpose: "milk", IdempotencyKey: "retry-me"}

	var wg sync.WaitGroup
	ids := make(chan string, 50)
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec, _, err := svc.Create(ctx, "agt_1", req)
			if err != nil {
				t.Error(err)
				return
			}
			ids <- rec.ID
		}()
	}
	wg.Wait()
	close(ids)
	unique := map[string]bool{}
	for id := range ids {
		unique[id] = true
	}
	var rows, events int
	_ = conn.QueryRowContext(ctx, `SELECT count(*) FROM payment_intents`).Scan(&rows)
	_ = conn.QueryRowContext(ctx, `SELECT count(*) FROM outbox WHERE topic = 'piegen.intent.received'`).Scan(&events)
	if len(unique) != 1 || rows != 1 || events != 1 {
		t.Fatalf("%d ids, %d rows, %d events; want 1 each", len(unique), rows, events)
	}

	req.AmountPaise = 99000
	if _, _, err := svc.Create(ctx, "agt_1", req); err != intents.ErrKeyReused {
		t.Fatalf("reused key: %v", err)
	}
}
