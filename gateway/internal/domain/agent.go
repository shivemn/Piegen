package domain

import (
	"crypto/ed25519"
	"fmt"
	"time"
)

// AgentStatus controls whether an agent may start payments.
type AgentStatus string

const (
	AgentActive    AgentStatus = "active"
	AgentSuspended AgentStatus = "suspended" // paused by the fatigue guard or the user; can be resumed
	AgentRevoked   AgentStatus = "revoked"   // kill switch; permanent
)

var agentTransitions = map[AgentStatus][]AgentStatus{
	AgentActive:    {AgentSuspended, AgentRevoked},
	AgentSuspended: {AgentActive, AgentRevoked},
}

// Agent is one AI agent identity, owned by a user.
type Agent struct {
	ID        string
	UserID    string
	Name      string
	PublicKey ed25519.PublicKey
	Status    AgentStatus
	CreatedAt time.Time
}

// CanTransact reports whether the agent may start a new payment.
func (a Agent) CanTransact() bool { return a.Status == AgentActive }

// SetStatus changes the agent's status if the move is allowed.
func (a *Agent) SetStatus(to AgentStatus) error {
	for _, ok := range agentTransitions[a.Status] {
		if ok == to {
			a.Status = to
			return nil
		}
	}
	return fmt.Errorf("%w: agent %s -> %s", ErrIllegalTransition, a.Status, to)
}

// Verify checks an agent's signature over msg.
func (a Agent) Verify(msg, sig []byte) bool {
	return len(a.PublicKey) == ed25519.PublicKeySize && ed25519.Verify(a.PublicKey, msg, sig)
}
