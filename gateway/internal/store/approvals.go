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

const approvalView = `SELECT a.intent_id, a.user_id, p.agent_id, p.mandate_id, p.payee_vpa, p.purpose, p.amount_paise,
		COALESCE(d.risk_score, 0), COALESCE(array_to_json(d.reasons)::text, '[]'),
		a.status, a.step_up, a.created_at, a.expires_at, a.decided_at, COALESCE(a.decided_via, '')
	FROM approvals a
	JOIN payment_intents p ON p.id = a.intent_id
	LEFT JOIN decisions d ON d.intent_id = a.intent_id`

func scanApproval(row interface{ Scan(...any) error }) (approvals.View, error) {
	var v approvals.View
	var amount int64
	var reasons string
	var decided sql.NullTime
	err := row.Scan(&v.IntentID, &v.UserID, &v.AgentID, &v.MandateID, &v.PayeeVPA, &v.Purpose, &amount, &v.RiskScore, &reasons,
		&v.Status, &v.StepUp, &v.CreatedAt, &v.ExpiresAt, &decided, &v.DecidedVia)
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
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return intents.Record{}, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	rec, err := decideTx(ctx, tx, userID, intentID, approve, via, at)
	if err != nil {
		return intents.Record{}, err
	}
	return rec, tx.Commit()
}

func (s Approvals) ByIntent(ctx context.Context, intentID string) (approvals.View, error) {
	return scanApproval(s.DB.QueryRowContext(ctx, approvalView+` WHERE a.intent_id = $1`, intentID))
}

func (s Approvals) AddToken(ctx context.Context, intentID string, tokenHash [32]byte, expires time.Time) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO approval_tokens (token_hash, intent_id, expires_at) VALUES ($1, $2, $3)`,
		tokenHash[:], intentID, expires)
	return err
}

// tokenState explains why a token can't be used: unknown (or for another
// payment), used, or expired.
func tokenState(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, intentID string, tokenHash [32]byte, now time.Time) error {
	var used sql.NullTime
	var expires time.Time
	err := q.QueryRowContext(ctx, `SELECT used_at, expires_at FROM approval_tokens WHERE token_hash = $1 AND intent_id = $2`,
		tokenHash[:], intentID).Scan(&used, &expires)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return approvals.ErrTokenUnknown
	case err != nil:
		return err
	case used.Valid:
		return approvals.ErrTokenUsed
	case !expires.After(now):
		return approvals.ErrTokenExpired
	}
	return nil
}

func (s Approvals) ViewByToken(ctx context.Context, intentID string, tokenHash [32]byte, now time.Time) (approvals.View, error) {
	if err := tokenState(ctx, s.DB, intentID, tokenHash, now); err != nil {
		return approvals.View{}, err
	}
	return s.ByIntent(ctx, intentID)
}

func (s Approvals) DecideWithToken(ctx context.Context, intentID string, tokenHash [32]byte, approve bool, at time.Time) (intents.Record, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return intents.Record{}, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	var userID string
	err = tx.QueryRowContext(ctx, `UPDATE approval_tokens t SET used_at = $3 FROM approvals a
		WHERE t.token_hash = $1 AND t.intent_id = $2 AND t.used_at IS NULL AND t.expires_at > $3 AND a.intent_id = t.intent_id
		RETURNING a.user_id`, tokenHash[:], intentID, at).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return intents.Record{}, tokenState(ctx, tx, intentID, tokenHash, at)
	}
	if err != nil {
		return intents.Record{}, err
	}
	rec, err := decideTx(ctx, tx, userID, intentID, approve, approvals.ViaPush, at)
	if err != nil {
		return intents.Record{}, err
	}
	return rec, tx.Commit()
}

// decideTx records a user's answer inside tx.
func decideTx(ctx context.Context, tx *sql.Tx, userID, intentID string, approve bool, via string, at time.Time) (intents.Record, error) {
	status, next, ev := "denied", domain.StateDenied, domain.EventDenied
	if approve {
		status, next, ev = "approved", domain.StateAuthorised, domain.EventApproved
	}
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
	return rec, nil
}
