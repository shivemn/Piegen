//go:build integration

package outbox

import (
	"context"
	"database/sql"
	"os"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/shivemn/piegen/gateway/db"
	"github.com/shivemn/piegen/gateway/internal/migrate"
)

// The real outbox table: enqueue in transactions, roll one back, drain the
// rest, and check every committed event went out exactly once.
func TestPGOutboxEndToEnd(t *testing.T) {
	url := os.Getenv("PIEGEN_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PIEGEN_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	conn, err := sql.Open("pgx", url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	ms, err := migrate.ParseMigrations(db.Migrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrate.Migrate(ctx, conn, ms); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = migrate.Rollback(context.Background(), conn, ms, len(ms)) })

	for i := range 30 {
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := Enqueue(ctx, tx, "piegen.intent.decided", map[string]int{"n": i}); err != nil {
			t.Fatal(err)
		}
		if i%10 == 9 {
			_ = tx.Rollback() // 3 of 30 never commit, so they must never be published
			continue
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}

	pub := newBroker()
	d := &Drainer{Source: PGSource{DB: conn}, Publisher: pub, BatchSize: 8}
	for {
		n, err := d.DrainOnce(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}

	if pub.count() != 27 || pub.attempts != 27 {
		t.Fatalf("stream %d, attempts %d; want 27 each", pub.count(), pub.attempts)
	}
	var left int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM outbox WHERE published_at IS NULL`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d left unpublished (%v)", left, err)
	}
}
