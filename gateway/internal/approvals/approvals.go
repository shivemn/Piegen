// Package approvals is the queue of payments waiting for their user: the
// pipeline parks a payment (state pending_approval, money held), the user
// approves or denies it, or it expires and the hold is released.
package approvals

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/shivemn/piegen/gateway/internal/budget"
	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/intents"
)

// How an approval was decided.
const (
	ViaInbox  = "inbox"  // the user, signed in (API or dashboard)
	ViaPush   = "push"   // a one-time link from a push notification
	ViaExpiry = "expiry" // nobody answered in time
)

var (
	ErrNotFound = errors.New("approvals: not found")
	ErrDecided  = errors.New("approvals: already decided")
	ErrExpired  = errors.New("approvals: expired")
)

// View is one approval as the user sees it.
type View struct {
	IntentID   string
	AgentID    string
	MandateID  string
	PayeeVPA   string
	Purpose    string
	Amount     domain.Money
	RiskScore  int
	Reasons    []domain.Reason
	Status     string
	CreatedAt  time.Time
	ExpiresAt  time.Time
	DecidedAt  *time.Time
	DecidedVia string
}

// Store keeps approvals.
type Store interface {
	// Pending lists the user's undecided, unexpired approvals, oldest first.
	Pending(ctx context.Context, userID string, now time.Time) ([]View, error)
	// Get returns one of the user's approvals, or ErrNotFound.
	Get(ctx context.Context, userID, intentID string) (View, error)
	// Decide records the user's answer and moves the payment to authorised
	// or denied, with a ledger row, in one transaction. ErrNotFound,
	// ErrDecided or ErrExpired explain a refusal.
	Decide(ctx context.Context, userID, intentID string, approve bool, via string, at time.Time) (intents.Record, error)
}

// Submitter sends an approved payment to the rail.
type Submitter interface {
	Submit(ctx context.Context, rec intents.Record) (intents.Record, error)
}

// Releaser frees a denied payment's budget hold.
type Releaser interface {
	Release(ctx context.Context, mandateID, intentID string) (budget.Outcome, domain.Money, error)
}

// Service decides approvals and carries out the result.
type Service struct {
	Store    Store
	Payments Submitter // nil: approved payments wait for the reconciler
	Budget   Releaser
	Now      func() time.Time
	Log      *slog.Logger
}

// Approve lets the payment go ahead and sends it to the rail.
func (s *Service) Approve(ctx context.Context, userID, intentID, via string) (intents.Record, error) {
	rec, err := s.Store.Decide(ctx, userID, intentID, true, via, s.now())
	if err != nil {
		return intents.Record{}, err
	}
	if s.Payments != nil {
		sent, err := s.Payments.Submit(ctx, rec)
		if err != nil {
			s.log().Warn("submit after approval failed; the reconciler will retry", "intent", intentID, "err", err)
			return rec, nil
		}
		rec = sent
	}
	return rec, nil
}

// Deny refuses the payment and frees its hold.
func (s *Service) Deny(ctx context.Context, userID, intentID, via string) (intents.Record, error) {
	rec, err := s.Store.Decide(ctx, userID, intentID, false, via, s.now())
	if err != nil {
		return intents.Record{}, err
	}
	if _, _, err := s.Budget.Release(ctx, rec.MandateID, rec.ID); err != nil {
		// The hold expires by itself, and the reconciler repairs the budget.
		s.log().Warn("release after deny failed", "intent", intentID, "err", err)
	}
	return rec, nil
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}
