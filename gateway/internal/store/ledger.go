package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
)

// DBTX is satisfied by *sql.DB, *sql.Conn and *sql.Tx.
type DBTX interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// ledgerLock serialises appends: the chain needs exactly one "last row".
const ledgerLock = 7_301_202_613

// AppendLedger adds one row to the ledger inside tx, so the row commits or
// rolls back together with the state change it records. The database checks
// the chain again in its insert trigger.
func AppendLedger(ctx context.Context, tx *sql.Tx, intentID string, ev domain.LedgerEvent, payload []byte, at time.Time) (domain.LedgerEntry, error) {
	// Held until tx ends; concurrent appenders queue here instead of racing for seq.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, ledgerLock); err != nil {
		return domain.LedgerEntry{}, fmt.Errorf("ledger lock: %w", err)
	}

	var prev *domain.LedgerEntry
	var last domain.LedgerEntry
	var hash []byte
	err := tx.QueryRowContext(ctx, `SELECT seq, hash FROM ledger ORDER BY seq DESC LIMIT 1`).Scan(&last.Seq, &hash)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// first row
	case err != nil:
		return domain.LedgerEntry{}, err
	default:
		copy(last.Hash[:], hash)
		prev = &last
	}

	e := domain.NextEntry(prev, intentID, ev, payload, at)
	_, err = tx.ExecContext(ctx,
		`INSERT INTO ledger (seq, intent_id, event, payload_hash, prev_hash, hash, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		e.Seq, e.IntentID, string(e.Event), e.PayloadHash[:], e.PrevHash[:], e.Hash[:], e.CreatedAt)
	if err != nil {
		return domain.LedgerEntry{}, fmt.Errorf("ledger append: %w", err)
	}
	return e, nil
}

// LedgerFirstBrokenSeq asks the database to recompute the chain. ok is true
// when the whole chain is intact; otherwise seq is the first bad row.
func LedgerFirstBrokenSeq(ctx context.Context, q DBTX) (seq int64, ok bool, err error) {
	var s sql.NullInt64
	if err := q.QueryRowContext(ctx, `SELECT ledger_first_broken_seq()`).Scan(&s); err != nil {
		return 0, false, err
	}
	return s.Int64, !s.Valid, nil
}
