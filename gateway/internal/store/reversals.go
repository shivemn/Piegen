package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/shivemn/piegen/gateway/internal/approvals"
	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/intents"
	"github.com/shivemn/piegen/gateway/internal/outbox"
	"github.com/shivemn/piegen/gateway/internal/reversal"
)

// Reversals implements reversal.Store, reversal.AgentStore and
// reversal.DrillStore on Postgres.
type Reversals struct{ DB *sql.DB }

var (
	_ reversal.Store      = Reversals{}
	_ reversal.AgentStore = Reversals{}
	_ reversal.DrillStore = Reversals{}
)

const planColumns = `kind, steps, reversible_until, status, attempts, COALESCE(requested_via, ''),
	COALESCE(refund_ref, ''), COALESCE(refund_id, ''), COALESCE(last_error, ''), next_attempt_at, updated_at`

type querier interface {
	QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row
}

// job reads a payment and its plan; lock adds FOR UPDATE to both.
func (s Reversals) job(ctx context.Context, q querier, intentID string, lock bool) (reversal.Job, error) {
	forUpdate := ""
	if lock {
		forUpdate = " FOR UPDATE"
	}
	rec, _, err := scanIntent(q.QueryRowContext(ctx, `SELECT `+intentColumns+` FROM payment_intents WHERE id = $1`+forUpdate, intentID))
	if errors.Is(err, intents.ErrNotFound) {
		return reversal.Job{}, reversal.ErrNotFound
	}
	if err != nil {
		return reversal.Job{}, err
	}
	j := reversal.Job{Intent: rec, Plan: domain.ReversalPlan{IntentID: rec.ID}}
	var kind, status, via string
	var steps []byte
	var until, next sql.NullTime
	err = q.QueryRowContext(ctx, `SELECT `+planColumns+` FROM reversal_plans WHERE intent_id = $1`+forUpdate, intentID).
		Scan(&kind, &steps, &until, &status, &j.Attempts, &via, &j.RefundRef, &j.RefundID, &j.LastError, &next, &j.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) { // denied payments, and none other, have no plan
		j.Plan.Kind = domain.ReversalNone
		return j, nil
	}
	if err != nil {
		return reversal.Job{}, err
	}
	j.Plan.Kind, j.Plan.Status, j.Plan.Steps = domain.ReversalKind(kind), domain.ReversalStatus(status), steps
	j.Plan.ReversibleUntil, j.NextAttemptAt, j.Via = until.Time, next.Time, reversal.Via(via)
	return j, nil
}

func (s Reversals) Get(ctx context.Context, intentID string) (reversal.Job, error) {
	return s.job(ctx, s.DB, intentID, false)
}

func (s Reversals) ByTxn(ctx context.Context, railTxnID string) (reversal.Job, error) {
	var id string
	err := s.DB.QueryRowContext(ctx, `SELECT id FROM payment_intents WHERE rail_txn_id = $1`, railTxnID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return reversal.Job{}, reversal.ErrNotFound
	}
	if err != nil {
		return reversal.Job{}, err
	}
	return s.Get(ctx, id)
}

func (s Reversals) Claim(ctx context.Context, userID, intentID string, via reversal.Via, now time.Time) (reversal.Job, bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return reversal.Job{}, false, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit

	j, err := s.job(ctx, tx, intentID, true)
	if err != nil {
		return reversal.Job{}, false, err
	}
	if userID != "" {
		var owner string
		if err := tx.QueryRowContext(ctx, `SELECT user_id FROM agents WHERE id = $1`, j.Intent.AgentID).Scan(&owner); err != nil {
			return reversal.Job{}, false, err
		}
		if owner != userID {
			return reversal.Job{}, false, reversal.ErrNotFound
		}
	}
	switch {
	case j.Intent.State == domain.StateReversed || j.Plan.Status == domain.ReversalDone:
		return j, false, reversal.ErrReversed
	case j.Intent.State != domain.StateSettled:
		return j, false, fmt.Errorf("%w: it is %s", reversal.ErrNotSettled, j.Intent.State)
	case j.Plan.Kind == domain.ReversalNone:
		return j, false, reversal.ErrIrreversible
	case j.Plan.Status == domain.ReversalExecuting:
		return j, false, nil // already running
	case !now.Before(j.Plan.ReversibleUntil):
		return j, false, fmt.Errorf("%w: it closed at %s", reversal.ErrWindowPassed, j.Plan.ReversibleUntil.UTC().Format(time.RFC3339))
	}
	ref := fmt.Sprintf("%s-u%d", intentID, j.Attempts+1)
	if _, err := tx.ExecContext(ctx, `UPDATE reversal_plans SET status = 'executing', attempts = attempts + 1,
			requested_via = COALESCE(requested_via, $2), refund_ref = $3, refund_id = NULL, next_attempt_at = NULL, updated_at = $4
		WHERE intent_id = $1`, intentID, string(via), ref, now); err != nil {
		return reversal.Job{}, false, err
	}
	if j.Attempts == 0 {
		if err := outbox.Enqueue(ctx, tx, "piegen.reversal.started", map[string]any{
			"intent_id": intentID, "agent_id": j.Intent.AgentID, "amount_paise": int64(j.Intent.Amount), "via": via,
		}); err != nil {
			return reversal.Job{}, false, err
		}
	}
	if j, err = s.job(ctx, tx, intentID, false); err != nil {
		return reversal.Job{}, false, err
	}
	return j, true, tx.Commit()
}

func (s Reversals) SetRefundID(ctx context.Context, intentID, ref, refundID string, at time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE reversal_plans SET refund_id = $3, updated_at = $4
		WHERE intent_id = $1 AND refund_ref = $2 AND status = 'executing'`, intentID, ref, refundID, at)
	return err
}

func (s Reversals) Done(ctx context.Context, intentID, refundID string, payload []byte, at time.Time) (intents.Record, bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return intents.Record{}, false, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit

	rec, _, err := scanIntent(tx.QueryRowContext(ctx, `UPDATE payment_intents SET state = 'reversed', updated_at = $2
		WHERE id = $1 AND state = 'settled' RETURNING `+intentColumns, intentID, at))
	if errors.Is(err, intents.ErrNotFound) {
		_ = tx.Rollback()
		cur, err := Intents(s).Get(ctx, intentID)
		return cur, false, err
	}
	if err != nil {
		return intents.Record{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE reversal_plans SET status = 'done', refund_id = $2, next_attempt_at = NULL, updated_at = $3
		WHERE intent_id = $1`, intentID, refundID, at); err != nil {
		return intents.Record{}, false, err
	}
	if _, err := AppendLedger(ctx, tx, intentID, domain.EventReversed, payload, at); err != nil {
		return intents.Record{}, false, err
	}
	if err := outbox.Enqueue(ctx, tx, "piegen.intent.reversed", map[string]any{
		"intent_id": intentID, "agent_id": rec.AgentID, "mandate_id": rec.MandateID, "amount_paise": int64(rec.Amount),
		"payee_vpa": rec.PayeeVPA, "refund_id": refundID, "state": domain.StateReversed,
	}); err != nil {
		return intents.Record{}, false, err
	}
	return rec, true, tx.Commit()
}

func (s Reversals) Failed(ctx context.Context, intentID, ref, reason string, retryAt, at time.Time) (bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	next := sql.NullTime{Time: retryAt, Valid: !retryAt.IsZero()}
	status := "planned"
	if !next.Valid {
		status = "failed"
	}
	var agent string
	var attempts int
	err = tx.QueryRowContext(ctx, `UPDATE reversal_plans r SET status = $5, last_error = $3, next_attempt_at = $4, updated_at = $6
		FROM payment_intents p WHERE p.id = r.intent_id AND r.intent_id = $1 AND r.refund_ref = $2 AND r.status = 'executing'
		RETURNING p.agent_id, r.attempts`, intentID, ref, reason, next, status, at).Scan(&agent, &attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if status == "failed" {
		if err := outbox.Enqueue(ctx, tx, "piegen.reversal.failed", map[string]any{
			"intent_id": intentID, "agent_id": agent, "attempts": attempts, "reason": reason,
		}); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

func (s Reversals) Due(ctx context.Context, now, cutoff time.Time, limit int) ([]reversal.Job, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT intent_id FROM reversal_plans
		WHERE attempts > 0 AND ((status = 'executing' AND updated_at < $2) OR (status = 'planned' AND next_attempt_at <= $1))
		UNION
		SELECT p.id FROM payment_intents p
		JOIN agents a ON a.id = p.agent_id
		JOIN reversal_plans r ON r.intent_id = p.id
		WHERE a.status = 'revoked' AND p.state = 'settled' AND r.kind = 'refund' AND r.status = 'planned'
		  AND r.attempts = 0 AND r.reversible_until > $1
		LIMIT $3`, now, cutoff, limit)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]reversal.Job, 0, len(ids))
	for _, id := range ids {
		j, err := s.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, nil
}

// Revoke implements reversal.AgentStore.
func (s Reversals) Revoke(ctx context.Context, userID, agentID string, at time.Time) (reversal.Revoked, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return reversal.Revoked{}, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit

	var out reversal.Revoked
	var status string
	err = tx.QueryRowContext(ctx, `SELECT status FROM agents WHERE id = $1 AND user_id = $2 FOR UPDATE`, agentID, userID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return reversal.Revoked{}, reversal.ErrAgentNotFound
	}
	if err != nil {
		return reversal.Revoked{}, err
	}
	out.AlreadyRevoked = status == string(domain.AgentRevoked)
	if !out.AlreadyRevoked {
		if _, err := tx.ExecContext(ctx, `UPDATE agents SET status = 'revoked' WHERE id = $1`, agentID); err != nil {
			return reversal.Revoked{}, err
		}
		if err := outbox.Enqueue(ctx, tx, "piegen.agent.revoked", map[string]any{
			"agent_id": agentID, "user_id": userID, "was": status,
		}); err != nil {
			return reversal.Revoked{}, err
		}
	}

	pending, err := ids(ctx, tx, `SELECT a.intent_id FROM approvals a JOIN payment_intents p ON p.id = a.intent_id
		WHERE p.agent_id = $1 AND a.status = 'pending' AND a.expires_at > $2 ORDER BY a.created_at`, agentID, at)
	if err != nil {
		return reversal.Revoked{}, err
	}
	for _, id := range pending {
		rec, err := decideTx(ctx, tx, userID, id, false, approvals.ViaContain, at)
		if err != nil {
			return reversal.Revoked{}, fmt.Errorf("cancel approval %s: %w", id, err)
		}
		out.Cancelled = append(out.Cancelled, rec)
	}
	if out.Settled, err = ids(ctx, tx, `SELECT id FROM payment_intents WHERE agent_id = $1 AND state = 'settled'
		ORDER BY created_at DESC, id DESC`, agentID); err != nil {
		return reversal.Revoked{}, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM payment_intents WHERE agent_id = $1
		AND state IN ('received', 'authorised', 'submitted', 'pending_check')`, agentID).Scan(&out.InFlight); err != nil {
		return reversal.Revoked{}, err
	}
	return out, tx.Commit()
}

// Contained implements reversal.AgentStore.
func (s Reversals) Contained(ctx context.Context, sum reversal.Summary) error {
	return outbox.Enqueue(ctx, s.DB, "piegen.agent.contained", sum)
}

// Record implements reversal.DrillStore.
func (s Reversals) Record(ctx context.Context, r reversal.DrillResult) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	if _, err := tx.ExecContext(ctx, `INSERT INTO drills (inverse, ok, detail, rail_txn_id, refund_id, started_at, finished_at)
		VALUES ($1, $2, $3, NULLIF($4, ''), NULLIF($5, ''), $6, $7)`,
		r.Inverse, r.OK, r.Detail, r.RailTxnID, r.RefundID, r.Started, r.Finished); err != nil {
		return err
	}
	topic := "piegen.drill.passed"
	if !r.OK {
		topic = "piegen.drill.failed"
	}
	if err := outbox.Enqueue(ctx, tx, topic, map[string]any{
		"inverse": r.Inverse, "ok": r.OK, "detail": r.Detail, "rail_txn_id": r.RailTxnID, "refund_id": r.RefundID,
		"took_ms": r.Finished.Sub(r.Started).Milliseconds(),
	}); err != nil {
		return err
	}
	return tx.Commit()
}

// LastRun implements reversal.DrillStore.
func (s Reversals) LastRun(ctx context.Context, inverse string) (time.Time, error) {
	var t sql.NullTime
	err := s.DB.QueryRowContext(ctx, `SELECT max(started_at) FROM drills WHERE inverse = $1`, inverse).Scan(&t)
	return t.Time, err
}

func ids(ctx context.Context, tx *sql.Tx, q string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
