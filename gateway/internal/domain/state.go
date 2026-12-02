package domain

import (
	"errors"
	"fmt"
)

// State is where a payment intent is in its life.
type State string

const (
	StateReceived        State = "received"
	StateAuthorised      State = "authorised"
	StatePendingApproval State = "pending_approval"
	StateSubmitted       State = "submitted"
	StatePendingCheck    State = "pending_check"
	StateSettled         State = "settled"
	StateDenied          State = "denied"
	StateExpired         State = "expired"
	StateFailed          State = "failed"
	StateReversed        State = "reversed"
)

// AllStates lists every state, in lifecycle order.
var AllStates = []State{
	StateReceived, StateAuthorised, StatePendingApproval, StateSubmitted, StatePendingCheck,
	StateSettled, StateDenied, StateExpired, StateFailed, StateReversed,
}

// ErrIllegalTransition is wrapped by every rejected state change.
var ErrIllegalTransition = errors.New("illegal state transition")

// transitions is the whole state machine. Anything not listed is rejected.
// It matches the payment-state diagram in the design doc.
var transitions = map[State][]State{
	StateReceived:        {StateAuthorised, StatePendingApproval, StateDenied},
	StatePendingApproval: {StateAuthorised, StateDenied, StateExpired},
	StateAuthorised:      {StateSubmitted},
	StateSubmitted:       {StateSettled, StateFailed, StatePendingCheck},
	StatePendingCheck:    {StateSettled, StateFailed},
	StateSettled:         {StateReversed},
}

// Valid reports whether s is a known state.
func (s State) Valid() bool {
	for _, k := range AllStates {
		if s == k {
			return true
		}
	}
	return false
}

// CanMoveTo reports whether from -> to is an allowed transition.
func (s State) CanMoveTo(to State) bool {
	for _, t := range transitions[s] {
		if t == to {
			return true
		}
	}
	return false
}

// Final reports whether nothing can happen to a payment in this state.
// Settled is not final: undo or the kill switch can still reverse it.
func (s State) Final() bool { return s.Valid() && len(transitions[s]) == 0 }

// MoneyHeld reports whether a budget hold exists for a payment in this state.
func (s State) MoneyHeld() bool {
	switch s {
	case StateAuthorised, StatePendingApproval, StateSubmitted, StatePendingCheck:
		return true
	}
	return false
}

func checkTransition(from, to State) error {
	if !from.CanMoveTo(to) {
		return fmt.Errorf("%w: %s -> %s", ErrIllegalTransition, from, to)
	}
	return nil
}
