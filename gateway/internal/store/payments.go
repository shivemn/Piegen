package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/intents"
	"github.com/shivemn/piegen/gateway/internal/outbox"
	"github.com/shivemn/piegen/gateway/internal/payments"
)

// Payments implements payments.Store on Postgres. Every state change is an
// UPDATE guarded by the expected current state, so racing callers (webhook,
// reconciler, API) each succeed at most once.
type Payments struct{ DB *sql.DB }

var _ payments.Store = Payments{}

func (s Payments) Get(ctx context.Context, id string) (intents.Record, error) {
	return Intents(s).Get(ctx, id)
}

func (s Payments) MarkSubmitted(ctx context.Context, id string, at time.Time) (intents.Record, bool, error) {
	rec, _, err := scanIntent(s.DB.QueryRowContext(ctx,
		`UPDATE payment_intents SET state = 'submitted', updated_at = $2 WHERE id = $1 AND state = 'authorised'
		 RETURNING `+intentColumns, id, at))
	if errors.Is(err, intents.ErrNotFound) {
		cur, err := s.Get(ctx, id)
		return cur, false, err
	}
	return rec, err == nil, err
}

func (s Payments) SetRailTxn(ctx context.Context, id, railTxnID string) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE payment_intents SET rail_txn_id = $2 WHERE id = $1 AND rail_txn_id IS NULL`, id, railTxnID)
	return err
}

func (s Payments) Finish(ctx context.Context, id string, to domain.State, railTxnID string, payload []byte, at time.Time) (intents.Record, bool, error) {
	ev := map[domain.State]domain.LedgerEvent{domain.StateSettled: domain.EventSettled, domain.StateFailed: domain.EventFailed}[to]
	if ev == "" {
		return intents.Record{}, false, errors.New("store: payments finish only as settled or failed")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return intents.Record{}, false, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit

	rec, _, err := scanIntent(tx.QueryRowContext(ctx,
		`UPDATE payment_intents SET state = $2, rail_txn_id = COALESCE(rail_txn_id, NULLIF($3, '')), updated_at = $4
		 WHERE id = $1 AND state IN ('submitted', 'pending_check')
		 RETURNING `+intentColumns, id, string(to), railTxnID, at))
	if errors.Is(err, intents.ErrNotFound) {
		_ = tx.Rollback()
		cur, err := s.Get(ctx, id)
		return cur, false, err
	}
	if err != nil {
		return intents.Record{}, false, err
	}
	if _, err := AppendLedger(ctx, tx, id, ev, payload, at); err != nil {
		return intents.Record{}, false, err
	}
	if err := outbox.Enqueue(ctx, tx, "piegen.intent."+string(to), map[string]any{
		"intent_id": id, "agent_id": rec.AgentID, "mandate_id": rec.MandateID, "amount_paise": int64(rec.Amount),
		"payee_vpa": rec.PayeeVPA, "rail_txn_id": rec.RailTxnID, "state": to,
	}); err != nil {
		return intents.Record{}, false, err
	}
	return rec, true, tx.Commit()
}
