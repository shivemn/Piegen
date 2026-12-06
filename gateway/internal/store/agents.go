package store

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"errors"
	"fmt"

	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/outbox"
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

// Reinstate makes a suspended agent active again. Only the agent's own
// user can, and only from suspended (a revoked agent stays revoked).
func (s Agents) Reinstate(ctx context.Context, userID, agentID string) (bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	res, err := tx.ExecContext(ctx, `UPDATE agents SET status = 'active' WHERE id = $1 AND user_id = $2 AND status = 'suspended'`,
		agentID, userID)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	if err := outbox.Enqueue(ctx, tx, "piegen.agent.reinstated", map[string]any{"agent_id": agentID, "user_id": userID}); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// Owner returns the user an agent belongs to.
func (s Agents) Owner(ctx context.Context, agentID string) (string, error) {
	var userID string
	err := s.DB.QueryRowContext(ctx, `SELECT user_id FROM agents WHERE id = $1`, agentID).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("%w: %s", ErrAgentNotFound, agentID)
	}
	return userID, err
}

// ForUser lists the user's agents, oldest first.
func (s Agents) ForUser(ctx context.Context, userID string) ([]domain.Agent, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, user_id, name, public_key, status, created_at FROM agents
		WHERE user_id = $1 ORDER BY created_at, id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Agent
	for rows.Next() {
		var a domain.Agent
		var status string
		var key []byte
		if err := rows.Scan(&a.ID, &a.UserID, &a.Name, &key, &status, &a.CreatedAt); err != nil {
			return nil, err
		}
		a.PublicKey, a.Status = key, domain.AgentStatus(status)
		out = append(out, a)
	}
	return out, rows.Err()
}
