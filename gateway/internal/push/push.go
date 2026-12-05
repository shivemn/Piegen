// Package push asks users for approvals by web push (ADR 5).
//
// A browser joins a user's account by pairing: the user, signed in, asks
// for a link; opening it on a phone subscribes that phone's browser with a
// one-time code, so the phone never needs the user's keys. Each approval
// request then goes to every paired browser, with its own one-time link
// token that opens the approval page and decides it, once.
package push

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/shivemn/piegen/gateway/internal/approvals"
	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/intents"
	"github.com/shivemn/piegen/gateway/internal/webpush"
)

// ErrBadCode means a pairing code is unknown, used or expired.
var ErrBadCode = errors.New("push: pairing code is not valid")

// Stored is a saved browser subscription.
type Stored struct {
	ID string
	webpush.Subscription
}

// Store keeps pairings and subscriptions.
type Store interface {
	CreatePairing(ctx context.Context, userID string, codeHash [32]byte, expires time.Time) error
	Subscribe(ctx context.Context, codeHash [32]byte, sub webpush.Subscription, userAgent string, at time.Time) (string, error)
	Subscriptions(ctx context.Context, userID string) ([]Stored, error)
	Sent(ctx context.Context, id string, at time.Time) error
	Delete(ctx context.Context, id string) error
}

// Sender is webpush.Sender's one method.
type Sender interface {
	Send(ctx context.Context, sub webpush.Subscription, payload []byte, ttl time.Duration) error
}

// Service pairs browsers and sends approval requests.
type Service struct {
	Store     Store
	Approvals *approvals.Service
	Sender    Sender
	PublicURL string // where browsers reach the gateway, e.g. https://piegen.example
	// Owners finds an agent's user, to alert them when it is suspended.
	Owners interface {
		Owner(ctx context.Context, agentID string) (string, error)
	}
	PairTTL time.Duration
	Now     func() time.Time
	Log     *slog.Logger
}

// Pair makes a one-time link that subscribes a browser for userID.
func (s *Service) Pair(ctx context.Context, userID string) (string, time.Time, error) {
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, err
	}
	code := base64.RawURLEncoding.EncodeToString(raw)
	ttl := s.PairTTL
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	expires := s.now().Add(ttl)
	if err := s.Store.CreatePairing(ctx, userID, sha256.Sum256([]byte(code)), expires); err != nil {
		return "", time.Time{}, err
	}
	// The code rides in the fragment, which browsers never send to servers or logs.
	return strings.TrimRight(s.PublicURL, "/") + "/push/pair#code=" + code, expires, nil
}

// Subscribe saves a browser, using up its pairing code.
func (s *Service) Subscribe(ctx context.Context, code string, sub webpush.Subscription, userAgent string) error {
	if err := sub.Validate(); err != nil {
		return err
	}
	if hs, ok := s.Sender.(interface{ HostAllowed(string) bool }); ok && !hs.HostAllowed(sub.Endpoint) {
		return fmt.Errorf("push: %s is not a known push service", sub.Endpoint)
	}
	id, err := s.Store.Subscribe(ctx, sha256.Sum256([]byte(code)), sub, userAgent, s.now())
	if err == nil {
		s.log().Info("browser paired for push", "subscription", id)
	}
	return err
}

// Message is what the service worker receives: an approval request, or an
// alert (no buttons, nothing to decide).
type Message struct {
	Kind     string   `json:"kind"` // "approval" or "alert"
	Title    string   `json:"title"`
	Body     string   `json:"body"`
	IntentID string   `json:"intent_id"`
	URL      string   `json:"url"`
	Token    string   `json:"token"`
	Expires  string   `json:"expires_at"`
	Reasons  []string `json:"reasons"`
	StepUp   bool     `json:"step_up"` // approving needs the PIN, so only the page can approve
}

// Notify sends an approval request to every browser the approval's user
// paired, each with its own one-time token. It returns how many got it.
// Failures are logged: an unsent push never blocks anything, because the
// inbox still has the approval and the approval still expires.
func (s *Service) Notify(ctx context.Context, intentID string) (int, error) {
	v, err := s.Approvals.Store.ByIntent(ctx, intentID)
	if err != nil {
		return 0, err
	}
	if v.Status != "pending" || !v.ExpiresAt.After(s.now()) {
		return 0, nil
	}
	reasons := make([]string, 0, 3)
	for i, r := range v.Reasons {
		if i == 3 {
			break
		}
		reasons = append(reasons, string(r))
	}
	payload := func() ([]byte, error) {
		token, err := s.Approvals.NewToken(ctx, v)
		if err != nil {
			return nil, err
		}
		return json.Marshal(Message{
			Kind:     "approval",
			Title:    fmt.Sprintf("Approve %s to %s?", v.Amount, v.PayeeVPA),
			Body:     fmt.Sprintf("Agent %s · risk %d · expires %s", v.AgentID, v.RiskScore, v.ExpiresAt.In(ist).Format("15:04")),
			IntentID: v.IntentID,
			URL:      "/approve/" + v.IntentID + "#t=" + token,
			Token:    token,
			Expires:  v.ExpiresAt.UTC().Format(time.RFC3339),
			Reasons:  reasons,
			StepUp:   v.StepUp,
		})
	}
	return s.broadcast(ctx, v.UserID, payload, v.ExpiresAt.Sub(s.now()), intentID)
}

// AfterDecision tells the user what a fresh decision needs from them: an
// approval request for a parked payment, or an alert when the fatigue guard
// suspended the agent.
func (s *Service) AfterDecision(ctx context.Context, rec intents.Record, d domain.Decision) error {
	switch {
	case rec.State == domain.StatePendingApproval:
		_, err := s.Notify(ctx, rec.ID)
		return err
	case slices.Contains(d.Reasons, domain.ReasonApprovalFatigue):
		_, err := s.AlertSuspended(ctx, rec.AgentID)
		return err
	}
	return nil
}

// AlertSuspended tells an agent's user, on every paired browser, that the
// agent was suspended for asking for approval too often.
func (s *Service) AlertSuspended(ctx context.Context, agentID string) (int, error) {
	if s.Owners == nil {
		return 0, nil
	}
	userID, err := s.Owners.Owner(ctx, agentID)
	if err != nil {
		return 0, err
	}
	msg, _ := json.Marshal(Message{
		Kind:  "alert",
		Title: fmt.Sprintf("Agent %s suspended", agentID),
		Body:  "It asked you to approve payments too many times in an hour, so Piegen stopped it. Nothing it asks will be paid until you reinstate it.",
	})
	return s.broadcast(ctx, userID, func() ([]byte, error) { return msg, nil }, time.Hour, agentID)
}

// ReversalFailed tells the agent's user that undoing a payment failed
// after every retry, so they need to sort it out with the payee or bank.
func (s *Service) ReversalFailed(ctx context.Context, rec intents.Record, reason string) error {
	if s.Owners == nil {
		return nil
	}
	userID, err := s.Owners.Owner(ctx, rec.AgentID)
	if err != nil {
		return err
	}
	msg, _ := json.Marshal(Message{
		Kind:  "alert",
		Title: fmt.Sprintf("Refund of %s to %s failed", rec.Amount, rec.PayeeVPA),
		Body:  "Piegen tried to undo this payment and the refund failed (" + reason + "). You can try Undo again, or ask the payee for the money back.",
	})
	_, err = s.broadcast(ctx, userID, func() ([]byte, error) { return msg, nil }, 24*time.Hour, rec.ID)
	return err
}

// broadcast sends one message per paired browser; payload is called per
// browser so each can carry its own token.
func (s *Service) broadcast(ctx context.Context, userID string, payload func() ([]byte, error), ttl time.Duration, ref string) (int, error) {
	subs, err := s.Store.Subscriptions(ctx, userID)
	if err != nil {
		return 0, err
	}
	sent := 0
	for _, sub := range subs {
		msg, err := payload()
		if err != nil {
			return sent, err
		}
		switch err := s.Sender.Send(ctx, sub.Subscription, msg, ttl); {
		case err == nil:
			sent++
			_ = s.Store.Sent(ctx, sub.ID, s.now())
		case errors.Is(err, webpush.ErrGone):
			s.log().Info("push subscription gone; removing it", "subscription", sub.ID)
			_ = s.Store.Delete(ctx, sub.ID)
		default:
			s.log().Warn("push failed", "subscription", sub.ID, "about", ref, "err", err)
		}
	}
	return sent, nil
}

var ist = time.FixedZone("IST", 5*3600+1800)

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
