package domain

import (
	"errors"
	"fmt"
	"time"
)

var ErrInvalidIntent = errors.New("invalid payment intent")

// MaxIdempotencyKeyLen bounds the agent-chosen idempotency key.
const MaxIdempotencyKeyLen = 128

// Intent is one payment an agent tried to make.
type Intent struct {
	ID             string
	AgentID        string
	MandateID      string
	IdempotencyKey string
	PayeeVPA       string
	Category       string
	Amount         Money
	Purpose        string
	State          State
	RailTxnID      string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// NewIntent builds an intent in the received state, or explains what is wrong.
func NewIntent(id, agentID, mandateID, idemKey, payee, category, purpose string, amount Money, at time.Time) (Intent, error) {
	var errs []error
	if id == "" || agentID == "" || mandateID == "" {
		errs = append(errs, errors.New("id, agent and mandate are required"))
	}
	if idemKey == "" || len(idemKey) > MaxIdempotencyKeyLen {
		errs = append(errs, fmt.Errorf("idempotency key must be 1-%d characters", MaxIdempotencyKeyLen))
	}
	if !ValidVPA(payee) {
		errs = append(errs, fmt.Errorf("payee %q is not a valid UPI ID", payee))
	}
	if amount <= 0 {
		errs = append(errs, errors.New("amount must be positive"))
	}
	if len(errs) > 0 {
		return Intent{}, fmt.Errorf("%w: %w", ErrInvalidIntent, errors.Join(errs...))
	}

	return Intent{
		ID: id, AgentID: agentID, MandateID: mandateID, IdempotencyKey: idemKey,
		PayeeVPA: payee, Category: category, Amount: amount, Purpose: purpose,
		State: StateReceived, CreatedAt: at, UpdatedAt: at,
	}, nil
}

// MoveTo changes state if the state machine allows it.
func (i *Intent) MoveTo(to State, at time.Time) error {
	if err := checkTransition(i.State, to); err != nil {
		return fmt.Errorf("intent %s: %w", i.ID, err)
	}
	i.State = to
	i.UpdatedAt = at
	return nil
}
