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

func (s Lists) PaymentsUnder(ctx context.Context, userID, mandateID string, limit int) ([]intents.Record, error) {
	return Intents(s).ForMandate(ctx, userID, mandateID, limit)
}
