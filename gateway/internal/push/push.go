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
	"strings"
	"time"

	"github.com/shivemn/piegen/gateway/internal/approvals"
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
	PairTTL   time.Duration
	Now       func() time.Time
	Log       *slog.Logger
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

// Message is what the service worker receives.
type Message struct {
	Title    string   `json:"title"`
	Body     string   `json:"body"`
	IntentID string   `json:"intent_id"`
	URL      string   `json:"url"`
	Token    string   `json:"token"`
	Expires  string   `json:"expires_at"`
	Reasons  []string `json:"reasons"`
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
	subs, err := s.Store.Subscriptions(ctx, v.UserID)
	if err != nil {
		return 0, err
	}
	reasons := make([]string, 0, 3)
	for i, r := range v.Reasons {
		if i == 3 {
			break
		}
		reasons = append(reasons, string(r))
	}
	sent := 0
	for _, sub := range subs {
		token, err := s.Approvals.NewToken(ctx, v)
		if err != nil {
			return sent, err
		}
		msg, _ := json.Marshal(Message{
			Title:    fmt.Sprintf("Approve %s to %s?", v.Amount, v.PayeeVPA),
			Body:     fmt.Sprintf("Agent %s · risk %d · expires %s", v.AgentID, v.RiskScore, v.ExpiresAt.In(ist).Format("15:04")),
			IntentID: v.IntentID,
			URL:      "/approve/" + v.IntentID + "#t=" + token,
			Token:    token,
			Expires:  v.ExpiresAt.UTC().Format(time.RFC3339),
			Reasons:  reasons,
		})
		ttl := v.ExpiresAt.Sub(s.now())
		switch err := s.Sender.Send(ctx, sub.Subscription, msg, ttl); {
		case err == nil:
			sent++
			_ = s.Store.Sent(ctx, sub.ID, s.now())
		case errors.Is(err, webpush.ErrGone):
			s.log().Info("push subscription gone; removing it", "subscription", sub.ID)
			_ = s.Store.Delete(ctx, sub.ID)
		default:
			s.log().Warn("push failed", "subscription", sub.ID, "intent", intentID, "err", err)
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
