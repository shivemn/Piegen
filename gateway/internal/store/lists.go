package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/intents"
)

// Lists implements api.Lists: what a user owns, for the dashboard.
type Lists struct{ DB *sql.DB }

func (s Lists) MandatesFor(ctx context.Context, userID string) ([]domain.Mandate, error) {
	return Mandates(s).ForUser(ctx, userID)
}

func (s Lists) AgentsFor(ctx context.Context, userID string) ([]domain.Agent, error) {
	return Agents(s).ForUser(ctx, userID)
}

// PlansUnder returns the reversal plans of the payments under one of the
// user's mandates, by intent id.
func (s Lists) PlansUnder(ctx context.Context, userID, mandateID string) (map[string]domain.ReversalPlan, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT r.intent_id, r.kind, r.reversible_until, r.status
		FROM reversal_plans r JOIN payment_intents i ON i.id = r.intent_id
		WHERE i.mandate_id = $1 AND EXISTS (SELECT 1 FROM mandates m WHERE m.id = $1 AND m.user_id = $2)`, mandateID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]domain.ReversalPlan{}
	for rows.Next() {
		var p domain.ReversalPlan
		var until sql.NullTime
		if err := rows.Scan(&p.IntentID, &p.Kind, &until, &p.Status); err != nil {
			return nil, err
		}
		p.ReversibleUntil = until.Time
		out[p.IntentID] = p
	}
	return out, rows.Err()
}

func (s Lists) PaymentsUnder(ctx context.Context, userID, mandateID string, limit int) ([]intents.Record, error) {
	return Intents(s).ForMandate(ctx, userID, mandateID, limit)
}

// IntentFor returns one of the user's payments (made by any of their agents).
func (s Lists) IntentFor(ctx context.Context, userID, intentID string) (intents.Record, error) {
	r, _, err := scanIntent(s.DB.QueryRowContext(ctx, `SELECT `+intentColumns+` FROM payment_intents
		WHERE id = $1 AND agent_id IN (SELECT id FROM agents WHERE user_id = $2)`, intentID, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return intents.Record{}, intents.ErrNotFound
	}
	return r, err
}

// LedgerRow is one of a user's ledger rows, with what it records and
// whether it still checks out.
type LedgerRow struct {
	domain.LedgerEntry
	AgentID  string
	PayeeVPA string
	Amount   domain.Money
	// HashOK: the row's hash is what its contents hash to. LinkOK: its
	// prev_hash is the hash of the row before it (all zeros for row 1).
	HashOK, LinkOK bool
}

// LedgerFor lists the user's ledger rows, newest first, before seq
// (0 for the latest), at most limit of them. Each row is rechecked by the
// database as it is read.
func (s Lists) LedgerFor(ctx context.Context, userID string, before int64, limit int) ([]LedgerRow, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT l.seq, l.intent_id, l.event, l.payload_hash, l.prev_hash, l.hash, l.created_at,
			i.agent_id, i.payee_vpa, i.amount_paise,
			l.hash = ledger_row_hash(l.prev_hash, l.seq, l.intent_id, l.event, l.payload_hash),
			l.prev_hash = COALESCE((SELECT p.hash FROM ledger p WHERE p.seq = l.seq - 1),
				CASE WHEN l.seq = 1 THEN '\x0000000000000000000000000000000000000000000000000000000000000000'::bytea END)
		FROM ledger l JOIN payment_intents i ON i.id = l.intent_id
		WHERE i.agent_id IN (SELECT id FROM agents WHERE user_id = $1) AND ($2 = 0 OR l.seq < $2)
		ORDER BY l.seq DESC LIMIT $3`, userID, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LedgerRow
	for rows.Next() {
		var r LedgerRow
		var ev string
		var payload, prev, hash []byte
		var paise int64
		var linkOK sql.NullBool
		if err := rows.Scan(&r.Seq, &r.IntentID, &ev, &payload, &prev, &hash, &r.CreatedAt,
			&r.AgentID, &r.PayeeVPA, &paise, &r.HashOK, &linkOK); err != nil {
			return nil, err
		}
		r.Event = domain.LedgerEvent(ev)
		copy(r.PayloadHash[:], payload)
		copy(r.PrevHash[:], prev)
		copy(r.Hash[:], hash)
		r.Amount = domain.Money(paise)
		r.LinkOK = linkOK.Valid && linkOK.Bool // no row before it (deleted) breaks the link
		out = append(out, r)
	}
	return out, rows.Err()
}
