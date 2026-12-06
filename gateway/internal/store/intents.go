package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/intents"
	"github.com/shivemn/piegen/gateway/internal/mandates"
	"github.com/shivemn/piegen/gateway/internal/outbox"
	"github.com/shivemn/piegen/gateway/internal/policy"
)

// Intents implements intents.Store on Postgres.
type Intents struct{ DB *sql.DB }

var _ intents.Store = Intents{}

func (s Intents) LatestMandate(ctx context.Context, id string) (domain.Mandate, error) {
	m, err := Mandates(s).Latest(ctx, id)
	if errors.Is(err, mandates.ErrNotFound) {
		return domain.Mandate{}, intents.ErrMandateNotFound
	}
	return m, err
}

const intentColumns = `id, agent_id, mandate_id, mandate_version, idempotency_key, payee_vpa, category,
	amount_paise, purpose, state, COALESCE(rail_txn_id, ''), created_at, updated_at, COALESCE(request_hash, '\x'::bytea)`

func scanIntent(row interface{ Scan(...any) error }) (intents.Record, [32]byte, error) {
	var r intents.Record
	var amount int64
	var state string
	var hash []byte
	err := row.Scan(&r.ID, &r.AgentID, &r.MandateID, &r.MandateVersion, &r.IdempotencyKey, &r.PayeeVPA,
		&r.Category, &amount, &r.Purpose, &state, &r.RailTxnID, &r.CreatedAt, &r.UpdatedAt, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return intents.Record{}, [32]byte{}, intents.ErrNotFound
	}
	if err != nil {
		return intents.Record{}, [32]byte{}, err
	}
	r.Amount, r.State = domain.Money(amount), domain.State(state)
	var h [32]byte
	copy(h[:], hash)
	return r, h, nil
}

func (s Intents) ByKey(ctx context.Context, agentID, key string) (intents.Record, [32]byte, error) {
	return scanIntent(s.DB.QueryRowContext(ctx,
		`SELECT `+intentColumns+` FROM payment_intents WHERE agent_id = $1 AND idempotency_key = $2`, agentID, key))
}

func (s Intents) Get(ctx context.Context, id string) (intents.Record, error) {
	r, _, err := scanIntent(s.DB.QueryRowContext(ctx, `SELECT `+intentColumns+` FROM payment_intents WHERE id = $1`, id))
	return r, err
}

// CreateOrGet inserts the intent and its "received" event in one
// transaction. The unique (agent_id, idempotency_key) constraint decides
// races: the loser inserts nothing and reads the winner's row.
func (s Intents) CreateOrGet(ctx context.Context, rec intents.Record, hash [32]byte) (intents.Record, [32]byte, bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return intents.Record{}, [32]byte{}, false, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit

	res, err := tx.ExecContext(ctx, `INSERT INTO payment_intents (id, agent_id, mandate_id, mandate_version,
			idempotency_key, payee_vpa, category, amount_paise, purpose, state, created_at, updated_at, request_hash)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $11, $12)
		ON CONFLICT (agent_id, idempotency_key) DO NOTHING`,
		rec.ID, rec.AgentID, rec.MandateID, rec.MandateVersion, rec.IdempotencyKey, rec.PayeeVPA, rec.Category,
		int64(rec.Amount), rec.Purpose, string(rec.State), rec.CreatedAt, hash[:])
	if err != nil {
		return intents.Record{}, [32]byte{}, false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		_ = tx.Rollback()
		existing, stored, err := s.ByKey(ctx, rec.AgentID, rec.IdempotencyKey)
		return existing, stored, false, err
	}

	if err := outbox.Enqueue(ctx, tx, "piegen.intent.received", map[string]any{
		"intent_id": rec.ID, "agent_id": rec.AgentID, "mandate_id": rec.MandateID,
		"payee_vpa": rec.PayeeVPA, "amount_paise": int64(rec.Amount),
	}); err != nil {
		return intents.Record{}, [32]byte{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return intents.Record{}, [32]byte{}, false, err
	}
	return rec, hash, true, nil
}

// Recent lists the agent's payments created since since, other than
// exceptIntentID, that moved or are moving money (or will once the user
// approves them, which doesn't count yet: only authorised onwards).
func (s Intents) Recent(ctx context.Context, agentID, exceptIntentID string, since time.Time) ([]policy.Recent, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT payee_vpa, amount_paise FROM payment_intents
		WHERE agent_id = $1 AND id <> $2 AND created_at >= $3
		  AND state IN ('authorised', 'submitted', 'pending_check', 'settled')
		ORDER BY created_at`, agentID, exceptIntentID, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []policy.Recent
	for rows.Next() {
		var r policy.Recent
		var paise int64
		if err := rows.Scan(&r.PayeeVPA, &paise); err != nil {
			return nil, err
		}
		r.Amount = domain.Money(paise)
		out = append(out, r)
	}
	return out, rows.Err()
}

// ForMandate lists the payments made under one of the user's mandates,
// oldest first (at most limit, the latest ones).
func (s Intents) ForMandate(ctx context.Context, userID, mandateID string, limit int) ([]intents.Record, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT * FROM (SELECT `+intentColumns+` FROM payment_intents
		WHERE mandate_id = $1 AND EXISTS (SELECT 1 FROM mandates m WHERE m.id = $1 AND m.user_id = $2)
		ORDER BY created_at DESC LIMIT $3) p ORDER BY created_at`, mandateID, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []intents.Record
	for rows.Next() {
		rec, _, err := scanIntent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}
