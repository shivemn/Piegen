package domain

import (
	"encoding/json"
	"time"
)

// ReversalKind says how a payment can be taken back.
type ReversalKind string

const (
	ReversalRefund ReversalKind = "refund" // upi.pay -> upi.refund
	ReversalNone   ReversalKind = "none"   // cannot be taken back
)

// ReversalStatus tracks a plan from creation to execution.
type ReversalStatus string

const (
	ReversalPlanned   ReversalStatus = "planned"
	ReversalExecuting ReversalStatus = "executing"
	ReversalDone      ReversalStatus = "done"
	ReversalFailed    ReversalStatus = "failed"
)

// ReversalPlan is written in the same transaction as the decision, before
// any money moves: afterwards, the state needed to undo may be gone.
type ReversalPlan struct {
	IntentID        string
	Kind            ReversalKind
	Steps           json.RawMessage
	ReversibleUntil time.Time
	Status          ReversalStatus
}

// CanUndo reports whether the plan can still be run at this time.
func (p ReversalPlan) CanUndo(at time.Time) bool {
	return p.Kind != ReversalNone &&
		(p.Status == ReversalPlanned || p.Status == ReversalFailed) &&
		at.Before(p.ReversibleUntil)
}
