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

// Ledger reads the ledger.
type Ledger struct{ DB *sql.DB }

// Rows returns one payment's ledger rows in order.
func (l Ledger) Rows(ctx context.Context, intentID string) ([]domain.LedgerEntry, error) {
	rows, err := l.DB.QueryContext(ctx, `SELECT seq, intent_id, event, payload_hash, prev_hash, hash, created_at
		FROM ledger WHERE intent_id = $1 ORDER BY seq`, intentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.LedgerEntry
	for rows.Next() {
		var e domain.LedgerEntry
		var ev string
		var payload, prev, hash []byte
		if err := rows.Scan(&e.Seq, &e.IntentID, &ev, &payload, &prev, &hash, &e.CreatedAt); err != nil {
			return nil, err
		}
		e.Event = domain.LedgerEvent(ev)
		copy(e.PayloadHash[:], payload)
		copy(e.PrevHash[:], prev)
		copy(e.Hash[:], hash)
		out = append(out, e)
	}
	return out, rows.Err()
}

// LedgerStatus is the result of recomputing the whole chain.
type LedgerStatus struct {
	OK          bool
	Rows        int64
	Head        domain.Hash // hash of the last row; publish it to make history unrewritable
	HeadSeq     int64
	FirstBroken int64 // set when !OK
}

// Verify recomputes every hash in the database and reports the head.
func (l Ledger) Verify(ctx context.Context) (LedgerStatus, error) {
	var st LedgerStatus
	broken, ok, err := LedgerFirstBrokenSeq(ctx, l.DB)
	if err != nil {
		return st, err
	}
	st.OK, st.FirstBroken = ok, broken
	var head []byte
	err = l.DB.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM ledger), seq, hash FROM ledger ORDER BY seq DESC LIMIT 1`).
		Scan(&st.Rows, &st.HeadSeq, &head)
	if errors.Is(err, sql.ErrNoRows) {
		return st, nil
	}
	copy(st.Head[:], head)
	return st, err
}
