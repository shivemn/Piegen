package store

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"errors"
	"fmt"

	"github.com/shivemn/piegen/gateway/internal/domain"
)

// ErrAgentNotFound means there is no agent with that id.
var ErrAgentNotFound = errors.New("agent not found")

// Agents reads agents from Postgres.
type Agents struct{ DB *sql.DB }

// Agent returns one agent.
func (s Agents) Agent(ctx context.Context, id string) (domain.Agent, error) {
	var a domain.Agent
	var pub []byte
	var status string
	err := s.DB.QueryRowContext(ctx, `SELECT id, user_id, name, public_key, status, created_at FROM agents WHERE id = $1`, id).
		Scan(&a.ID, &a.UserID, &a.Name, &pub, &status, &a.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Agent{}, fmt.Errorf("%w: %s", ErrAgentNotFound, id)
	}
	if err != nil {
		return domain.Agent{}, err
	}
	a.PublicKey, a.Status = ed25519.PublicKey(pub), domain.AgentStatus(status)
	return a, nil
}
