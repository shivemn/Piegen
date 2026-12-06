package store

import (
	"context"
	"database/sql"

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
