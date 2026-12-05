package reversal

import (
	"context"
	"errors"
	"time"

	"github.com/shivemn/piegen/gateway/internal/budget"
	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/intents"
)

// ErrAgentNotFound means the user has no agent with that id.
var ErrAgentNotFound = errors.New("reversal: no such agent")

// Revoked is what revoking an agent changed, in one transaction.
type Revoked struct {
	AlreadyRevoked bool
	Cancelled      []intents.Record // approvals cancelled (their payments are now denied)
	Settled        []string         // its settled payments, newest first
	InFlight       int              // authorised or submitted, not settled yet
}

// AgentStore revokes agents.
type AgentStore interface {
	// Revoke marks the user's agent revoked (its signatures stop verifying
	// at once), cancels its pending approvals, and lists its settled and
	// in-flight payments.
	Revoke(ctx context.Context, userID, agentID string, at time.Time) (Revoked, error)
	// Contained records the kill switch's outcome as an event.
	Contained(ctx context.Context, s Summary) error
}

// Holds frees budget holds.
type Holds interface {
	Release(ctx context.Context, mandateID, intentID string) (budget.Outcome, domain.Money, error)
}

// Summary is what the kill switch did.
type Summary struct {
	AgentID        string       `json:"agent_id"`
	AlreadyRevoked bool         `json:"already_revoked"`
	Cancelled      int          `json:"approvals_cancelled"`
	Reversed       []string     `json:"reversed"`
	Recovered      domain.Money `json:"recovered_paise"`
	Reversing      []string     `json:"reversing"`    // refunds the rail hasn't confirmed yet
	Failed         []string     `json:"failed"`       // refunds that failed; a person needs to look
	Irreversible   []string     `json:"irreversible"` // no inverse, or past the undo window
	InFlight       int          `json:"in_flight"`    // reversed by the reconciler once they settle
}

// Contain runs the kill switch for one of the user's agents:
//
//  1. revoke it, so its requests are refused from now on;
//  2. cancel its pending approvals and release their holds;
//  3. reverse its settled, still-reversible payments, newest first;
//  4. record a summary event.
//
// It waits up to Wait (shared) for the refunds. Running it again picks up
// what is left.
func (s *Service) Contain(ctx context.Context, userID, agentID string) (Summary, error) {
	if s.Agents == nil || s.Holds == nil {
		return Summary{}, errors.New("reversal: contain needs Agents and Holds")
	}
	rv, err := s.Agents.Revoke(ctx, userID, agentID, s.now())
	if err != nil {
		return Summary{}, err
	}
	sum := Summary{AgentID: agentID, AlreadyRevoked: rv.AlreadyRevoked, Cancelled: len(rv.Cancelled), InFlight: rv.InFlight}
	for _, rec := range rv.Cancelled {
		if _, _, err := s.Holds.Release(ctx, rec.MandateID, rec.ID); err != nil {
			s.log().Warn("hold not released after cancelling; it will expire", "intent", rec.ID, "err", err)
		}
	}

	var jobs []Job
	for _, id := range rv.Settled {
		job, err := s.start(ctx, "", id, ViaContain)
		switch {
		case errors.Is(err, ErrIrreversible), errors.Is(err, ErrWindowPassed):
			sum.Irreversible = append(sum.Irreversible, id)
			continue
		case errors.Is(err, ErrReversed), errors.Is(err, ErrNotSettled):
			continue // reversed meanwhile (by the user or an earlier run)
		case err != nil:
			s.log().Warn("contain: reversal not started", "intent", id, "err", err)
			sum.Failed = append(sum.Failed, id)
			continue
		}
		jobs = append(jobs, job)
	}

	deadline := time.Now().Add(s.wait0())
	for _, job := range jobs {
		job, err := s.wait(ctx, job, time.Until(deadline))
		if err != nil {
			return sum, err
		}
		switch job.Plan.Status {
		case domain.ReversalDone:
			sum.Reversed = append(sum.Reversed, job.Intent.ID)
			sum.Recovered += job.Intent.Amount
		case domain.ReversalFailed:
			sum.Failed = append(sum.Failed, job.Intent.ID)
		default:
			sum.Reversing = append(sum.Reversing, job.Intent.ID)
		}
	}
	return sum, s.Agents.Contained(ctx, sum)
}
