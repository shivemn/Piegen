package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/intents"
	"github.com/shivemn/piegen/gateway/internal/outbox"
	"github.com/shivemn/piegen/gateway/internal/reconcile"
)

// Reconcile implements reconcile.Store on Postgres.
type Reconcile struct{ DB *sql.DB }

var _ reconcile.Store = Reconcile{}

func (s Reconcile) Stale(ctx context.Context, state domain.State, before time.Time, limit int) ([]intents.Record, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+intentColumns+` FROM payment_intents
		WHERE state = $1 AND updated_at < $2 ORDER BY updated_at LIMIT $3`, string(state), before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []intents.Record
	for rows.Next() {
		r, _, err := scanIntent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s Reconcile) MarkPendingCheck(ctx context.Context, id string, at time.Time) (bool, error) {
	res, err := s.DB.ExecContext(ctx,
		`UPDATE payment_intents SET state = 'pending_check', updated_at = $2 WHERE id = $1 AND state = 'submitted'`, id, at)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// DueApprovals lists payments whose approval is pending at or past its expiry.
func (s Reconcile) DueApprovals(ctx context.Context, now time.Time, limit int) ([]intents.Record, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+intentColumns+` FROM payment_intents WHERE id IN (
		SELECT intent_id FROM approvals WHERE status = 'pending' AND expires_at <= $1 ORDER BY expires_at LIMIT $2)
		ORDER BY updated_at`, now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []intents.Record
	for rows.Next() {
		r, _, err := scanIntent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ExpireApproval marks a due approval and its payment expired, in one
// transaction, and queues an event. It does nothing to an approval that
// was decided or is not yet due.
func (s Reconcile) ExpireApproval(ctx context.Context, id string, at time.Time) (bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	res, err := tx.ExecContext(ctx, `UPDATE approvals SET status = 'expired', decided_at = $2, decided_via = 'expiry'
		WHERE intent_id = $1 AND status = 'pending' AND expires_at <= $2`, id, at)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	var agent, mandate string
	err = tx.QueryRowContext(ctx, `UPDATE payment_intents SET state = 'expired', updated_at = $2
		WHERE id = $1 AND state = 'pending_approval' RETURNING agent_id, mandate_id`, id, at).Scan(&agent, &mandate)
	if err != nil {
		return false, fmt.Errorf("expire %s: payment not waiting for approval: %w", id, err)
	}
	if err := outbox.Enqueue(ctx, tx, "piegen.intent.expired", map[string]any{
		"intent_id": id, "agent_id": agent, "mandate_id": mandate, "state": domain.StateExpired,
	}); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// LiveMandates lists mandates with payments whose mandate version is still
// valid (or ended within a day, so late settlements are still counted).
func (s Reconcile) LiveMandates(ctx context.Context, now time.Time) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT p.mandate_id FROM payment_intents p
		JOIN mandates m ON m.id = p.mandate_id AND m.version = p.mandate_version
		WHERE m.valid_until > $1 ORDER BY 1`, now.Add(-24*time.Hour))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s Reconcile) MandateMoney(ctx context.Context, mandateID string) ([]reconcile.MoneyRow, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, amount_paise, state, updated_at FROM payment_intents
		WHERE mandate_id = $1 AND state IN ('received', 'authorised', 'pending_approval', 'submitted', 'pending_check', 'settled')`,
		mandateID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []reconcile.MoneyRow
	for rows.Next() {
		var r reconcile.MoneyRow
		var amount int64
		var state string
		if err := rows.Scan(&r.IntentID, &amount, &state, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.Amount, r.State = domain.Money(amount), domain.State(state)
		out = append(out, r)
	}
	return out, rows.Err()
}
