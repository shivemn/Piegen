// Package approvals is the queue of payments waiting for their user: the
// pipeline parks a payment (state pending_approval, money held), the user
// approves or denies it, or it expires and the hold is released.
package approvals

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"log/slog"
	"time"

	"github.com/shivemn/piegen/gateway/internal/budget"
	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/intents"
)

// How an approval was decided.
const (
	ViaInbox   = "inbox"   // the user, signed in (API or dashboard)
	ViaPush    = "push"    // a one-time link from a push notification
	ViaExpiry  = "expiry"  // nobody answered in time
	ViaContain = "contain" // the kill switch cancelled it
)

var (
	ErrNotFound = errors.New("approvals: not found")
	ErrDecided  = errors.New("approvals: already decided")
	ErrExpired  = errors.New("approvals: expired")

	// One-time link tokens (from push notifications).
	ErrTokenUnknown = errors.New("approvals: no such link")
	ErrTokenUsed    = errors.New("approvals: link already used")
	ErrTokenExpired = errors.New("approvals: link expired")

	// ErrStepUpRequired means this approval needs the user's PIN.
	ErrStepUpRequired = errors.New("approvals: PIN required")
)

// View is one approval as the user sees it.
type View struct {
	IntentID   string
	UserID     string
	AgentID    string
	MandateID  string
	PayeeVPA   string
	Purpose    string
	Amount     domain.Money
	RiskScore  int
	Reasons    []domain.Reason
	Status     string
	StepUp     bool // approving needs the user's PIN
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

	// ByIntent returns any approval, for the gateway itself (sending pushes).
	ByIntent(ctx context.Context, intentID string) (View, error)
	// AddToken stores a one-time link token's hash for an approval.
	AddToken(ctx context.Context, intentID string, tokenHash [32]byte, expires time.Time) error
	// ViewByToken returns the approval a link opens, without using the link.
	ViewByToken(ctx context.Context, intentID string, tokenHash [32]byte, now time.Time) (View, error)
	// DecideWithToken uses the link and decides, in one transaction.
	DecideWithToken(ctx context.Context, intentID string, tokenHash [32]byte, approve bool, at time.Time) (intents.Record, error)
}

// Submitter sends an approved payment to the rail.
type Submitter interface {
	Submit(ctx context.Context, rec intents.Record) (intents.Record, error)
}

// Releaser frees a denied payment's budget hold.
type Releaser interface {
	Release(ctx context.Context, mandateID, intentID string) (budget.Outcome, domain.Money, error)
}

// PINs verifies a user's step-up PIN (stepup.Service).
type PINs interface {
	Verify(ctx context.Context, userID, pin string) error
}

// Service decides approvals and carries out the result.
type Service struct {
	Store    Store
	PINs     PINs      // nil: step-up approvals cannot be approved at all (fail closed)
	Payments Submitter // nil: approved payments wait for the reconciler
	Budget   Releaser
	Now      func() time.Time
	Log      *slog.Logger
}

// Approve lets the payment go ahead and sends it to the rail. pin is
// needed only for step-up approvals.
func (s *Service) Approve(ctx context.Context, userID, intentID, via, pin string) (intents.Record, error) {
	v, err := s.Store.Get(ctx, userID, intentID)
	if err != nil {
		return intents.Record{}, err
	}
	if err := s.stepUp(ctx, v, pin); err != nil {
		return intents.Record{}, err
	}
	return s.approved(ctx, intentID)(s.Store.Decide(ctx, userID, intentID, true, via, s.now()))
}

// Deny refuses the payment and frees its hold.
func (s *Service) Deny(ctx context.Context, userID, intentID, via string) (intents.Record, error) {
	return s.denied(ctx, intentID)(s.Store.Decide(ctx, userID, intentID, false, via, s.now()))
}

// ApproveWithToken approves through a one-time link from a notification.
// The PIN is checked before the link is used, so a mistyped PIN never costs
// the user their link.
func (s *Service) ApproveWithToken(ctx context.Context, intentID, token, pin string) (intents.Record, error) {
	v, err := s.Store.ViewByToken(ctx, intentID, HashToken(token), s.now())
	if err != nil {
		return intents.Record{}, err
	}
	if err := s.stepUp(ctx, v, pin); err != nil {
		return intents.Record{}, err
	}
	return s.approved(ctx, intentID)(s.Store.DecideWithToken(ctx, intentID, HashToken(token), true, s.now()))
}

// stepUp checks the PIN when the approval needs it.
func (s *Service) stepUp(ctx context.Context, v View, pin string) error {
	if !v.StepUp {
		return nil
	}
	if pin == "" || s.PINs == nil {
		return ErrStepUpRequired
	}
	return s.PINs.Verify(ctx, v.UserID, pin)
}

// DenyWithToken denies through a one-time link from a notification.
func (s *Service) DenyWithToken(ctx context.Context, intentID, token string) (intents.Record, error) {
	return s.denied(ctx, intentID)(s.Store.DecideWithToken(ctx, intentID, HashToken(token), false, s.now()))
}

// ViewWithToken shows what a link would decide, without using it.
func (s *Service) ViewWithToken(ctx context.Context, intentID, token string) (View, error) {
	return s.Store.ViewByToken(ctx, intentID, HashToken(token), s.now())
}

// NewToken makes a one-time link token for an approval, valid until the
// approval expires, and stores its hash. The token itself is returned once
// and never stored.
func (s *Service) NewToken(ctx context.Context, v View) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	return token, s.Store.AddToken(ctx, v.IntentID, HashToken(token), v.ExpiresAt)
}

// HashToken is how tokens are stored and looked up.
func HashToken(token string) [32]byte { return sha256.Sum256([]byte(token)) }

func (s *Service) approved(ctx context.Context, intentID string) func(intents.Record, error) (intents.Record, error) {
	return func(rec intents.Record, err error) (intents.Record, error) {
		if err != nil {
			return intents.Record{}, err
		}
		return s.afterApprove(ctx, intentID, rec)
	}
}

func (s *Service) denied(ctx context.Context, intentID string) func(intents.Record, error) (intents.Record, error) {
	return func(rec intents.Record, err error) (intents.Record, error) {
		if err != nil {
			return intents.Record{}, err
		}
		if _, _, err := s.Budget.Release(ctx, rec.MandateID, rec.ID); err != nil {
			// The hold expires by itself, and the reconciler repairs the budget.
			s.log().Warn("release after deny failed", "intent", intentID, "err", err)
		}
		return rec, nil
	}
}

func (s *Service) afterApprove(ctx context.Context, intentID string, rec intents.Record) (intents.Record, error) {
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
