package demo

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"time"

	"github.com/redis/go-redis/v9"
)

// The demo resets at 03:00 in India.
var ist = time.FixedZone("IST", 5*3600+1800)

const resetHour = 3

// demoDay is the demo day t falls in: a day runs from 03:00 IST to 03:00 IST.
func demoDay(t time.Time) string {
	return t.In(ist).Add(-resetHour * time.Hour).Format("2006-01-02")
}

// NextReset is the next 03:00 IST after t.
func NextReset(t time.Time) time.Time {
	l := t.In(ist)
	next := time.Date(l.Year(), l.Month(), l.Day(), resetHour, 0, 0, 0, ist)
	if !next.After(l) {
		next = next.AddDate(0, 0, 1)
	}
	return next
}

// ResetIfNewDay wipes the demo when it starts for the first time in a demo
// day: the public schema is dropped and recreated (the ledger refuses
// TRUNCATE and DELETE, as it should, so the whole schema goes), and the
// Redis database is flushed. The caller then runs the migrations as usual.
// The day of the last reset is kept outside the public schema, so it
// survives the reset. It reports whether it reset.
func ResetIfNewDay(ctx context.Context, db *sql.DB, rdb redis.UniversalClient, now time.Time, log *slog.Logger) (bool, error) {
	day := demoDay(now)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("demo reset: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// Serialize simultaneous cold starts across processes until commit.
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(745121, 3)"); err != nil {
		return false, fmt.Errorf("demo reset lock: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `CREATE SCHEMA IF NOT EXISTS piegen_demo;
		CREATE TABLE IF NOT EXISTS piegen_demo.resets (day DATE PRIMARY KEY, at TIMESTAMPTZ NOT NULL DEFAULT now())`); err != nil {
		return false, fmt.Errorf("demo reset: %w", err)
	}
	var done bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM piegen_demo.resets WHERE day = $1)`, day).Scan(&done); err != nil {
		return false, fmt.Errorf("demo reset: %w", err)
	}
	if done {
		return false, nil
	}
	log.Warn("demo: new day, wiping every sandbox", "day", day)
	if _, err := tx.ExecContext(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		return false, fmt.Errorf("demo reset: %w", err)
	}
	if err := rdb.FlushDB(ctx).Err(); err != nil {
		return false, fmt.Errorf("demo reset: redis: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO piegen_demo.resets (day) VALUES ($1) ON CONFLICT DO NOTHING`, day); err != nil {
		return false, fmt.Errorf("demo reset: %w", err)
	}
	return true, tx.Commit()
}

// ErrNightlyReset ends the gateway at the reset hour, so the platform
// restarts it and ResetIfNewDay wipes the demo on the way back up.
var ErrNightlyReset = fmt.Errorf("demo: nightly reset; restarting")

// Nightly cancels the gateway at the next reset.
func Nightly(ctx context.Context, cancel context.CancelCauseFunc, now func() time.Time) {
	t := time.NewTimer(time.Until(NextReset(now())))
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
		cancel(ErrNightlyReset)
	}
}
