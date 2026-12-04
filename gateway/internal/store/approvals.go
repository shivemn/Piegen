package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/shivemn/piegen/gateway/internal/approvals"
	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/intents"
	"github.com/shivemn/piegen/gateway/internal/outbox"
)

// Approvals implements approvals.Store on Postgres.
type Approvals struct{ DB *sql.DB }

var _ approvals.Store = Approvals{}

const approvalView = `SELECT a.intent_id, p.agent_id, p.mandate_id, p.payee_vpa, p.purpose, p.amount_paise,
		COALESCE(d.risk_score, 0), COALESCE(array_to_json(d.reasons)::text, '[]'),
		a.status, a.created_at, a.expires_at, a.decided_at, COALESCE(a.decided_via, '')
	FROM approvals a
	JOIN payment_intents p ON p.id = a.intent_id
	LEFT JOIN decisions d ON d.intent_id = a.intent_id`

func scanApproval(row interface{ Scan(...any) error }) (approvals.View, error) {
	var v approvals.View
	var amount int64
	var reasons string
	var decided sql.NullTime
	err := row.Scan(&v.IntentID, &v.AgentID, &v.MandateID, &v.PayeeVPA, &v.Purpose, &amount, &v.RiskScore, &reasons,
		&v.Status, &v.CreatedAt, &v.ExpiresAt, &decided, &v.DecidedVia)
	if errors.Is(err, sql.ErrNoRows) {
		return approvals.View{}, approvals.ErrNotFound
	}
	if err != nil {
		return approvals.View{}, err
	}
	var rs []string
	if err := json.Unmarshal([]byte(reasons), &rs); err != nil {
		return approvals.View{}, err
	}
	for _, r := range rs {
		v.Reasons = append(v.Reasons, domain.Reason(r))
	}
	v.Amount = domain.Money(amount)
	if decided.Valid {
		v.DecidedAt = &decided.Time
	}
	return v, nil
}

func (s Approvals) Pending(ctx context.Context, userID string, now time.Time) ([]approvals.View, error) {
	rows, err := s.DB.QueryContext(ctx, approvalView+`
		WHERE a.user_id = $1 AND a.status = 'pending' AND a.expires_at > $2 ORDER BY a.created_at`, userID, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []approvals.View{}
	for rows.Next() {
		v, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s Approvals) Get(ctx context.Context, userID, intentID string) (approvals.View, error) {
	return scanApproval(s.DB.QueryRowContext(ctx, approvalView+` WHERE a.intent_id = $1 AND a.user_id = $2`, intentID, userID))
}

func (s Approvals) Decide(ctx context.Context, userID, intentID string, approve bool, via string, at time.Time) (intents.Record, error) {
	status, next, ev := "denied", domain.StateDenied, domain.EventDenied
	if approve {
		status, next, ev = "approved", domain.StateAuthorised, domain.EventApproved
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return intents.Record{}, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit

	res, err := tx.ExecContext(ctx, `UPDATE approvals SET status = $3, decided_at = $4, decided_via = $5
		WHERE intent_id = $1 AND user_id = $2 AND status = 'pending' AND expires_at > $4`,
		intentID, userID, status, at, via)
	if err != nil {
		return intents.Record{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var cur string
		var expires time.Time
		err := tx.QueryRowContext(ctx, `SELECT status, expires_at FROM approvals WHERE intent_id = $1 AND user_id = $2`,
			intentID, userID).Scan(&cur, &expires)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return intents.Record{}, approvals.ErrNotFound
		case err != nil:
			return intents.Record{}, err
		case cur == "expired" || (cur == "pending" && !expires.After(at)):
			return intents.Record{}, approvals.ErrExpired
		default:
			return intents.Record{}, fmt.Errorf("%w: %s", approvals.ErrDecided, cur)
		}
	}

	rec, _, err := scanIntent(tx.QueryRowContext(ctx, `UPDATE payment_intents SET state = $2, updated_at = $3
		WHERE id = $1 AND state = 'pending_approval' RETURNING `+intentColumns, intentID, string(next), at))
	if err != nil {
		return intents.Record{}, fmt.Errorf("approval %s: payment not waiting for approval: %w", intentID, err)
	}
	payload, _ := json.Marshal(map[string]any{"intent_id": intentID, "event": ev, "decided_by": userID,
		"decided_via": via, "decided_at": at.UTC().Format(time.RFC3339Nano)})
	if _, err := AppendLedger(ctx, tx, intentID, ev, payload, at); err != nil {
		return intents.Record{}, err
	}
	if err := outbox.Enqueue(ctx, tx, "piegen.approval."+status, map[string]any{
		"intent_id": intentID, "user_id": userID, "agent_id": rec.AgentID, "via": via, "state": next,
	}); err != nil {
		return intents.Record{}, err
	}
	return rec, tx.Commit()
}
