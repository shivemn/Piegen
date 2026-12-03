// Package intents records the payments agents ask for. It makes every
// request idempotent: an agent that retries with the same idempotency key
// gets the first payment back, never a second one.
package intents

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
)

var (
	ErrNotFound        = errors.New("intent not found")
	ErrMandateNotFound = errors.New("mandate not found for this agent")
	ErrKeyReused       = errors.New("idempotency key was already used for a different request")
)

// Request is what an agent sends to pay.
type Request struct {
	MandateID      string `json:"mandate_id"`
	PayeeVPA       string `json:"payee_vpa"`
	Category       string `json:"category"`
	AmountPaise    int64  `json:"amount_paise"`
	Purpose        string `json:"purpose"`
	IdempotencyKey string `json:"idempotency_key"`
}

// Hash identifies the request's content, without the key itself.
func (r Request) Hash() [32]byte {
	b, _ := json.Marshal([]any{"piegen.intent.v1", r.MandateID, r.PayeeVPA, r.Category, r.AmountPaise, r.Purpose})
	return sha256.Sum256(b)
}

// Record is an intent with the mandate version it was made against.
type Record struct {
	domain.Intent
	MandateVersion int
}

// Store persists intents. CreateOrGet must be atomic on (agent, key): of
// many concurrent calls with the same pair, exactly one creates.
type Store interface {
	LatestMandate(ctx context.Context, mandateID string) (domain.Mandate, error) // ErrMandateNotFound
	ByKey(ctx context.Context, agentID, key string) (Record, [32]byte, error)    // ErrNotFound
	CreateOrGet(ctx context.Context, rec Record, hash [32]byte) (Record, [32]byte, bool, error)
	Get(ctx context.Context, id string) (Record, error) // ErrNotFound
}

// Service applies the rules.
type Service struct {
	Store Store
	Now   func() time.Time
}

// Create records a new intent, or returns the one already made with this key.
// created is false for a repeat.
func (s *Service) Create(ctx context.Context, agentID string, req Request) (Record, bool, error) {
	hash := req.Hash()

	// A retry is answered from what was stored, even if the mandate has
	// changed since: the agent must see the same result every time.
	if rec, stored, err := s.Store.ByKey(ctx, agentID, req.IdempotencyKey); err == nil {
		if stored != hash {
			return Record{}, false, ErrKeyReused
		}
		return rec, false, nil
	} else if !errors.Is(err, ErrNotFound) {
		return Record{}, false, err
	}

	m, err := s.Store.LatestMandate(ctx, req.MandateID)
	if errors.Is(err, ErrMandateNotFound) || (err == nil && m.AgentID != agentID) {
		return Record{}, false, ErrMandateNotFound
	}
	if err != nil {
		return Record{}, false, err
	}

	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	in, err := domain.NewIntent(newID(), agentID, m.ID, req.IdempotencyKey, req.PayeeVPA, req.Category,
		req.Purpose, domain.Money(req.AmountPaise), now)
	if err != nil {
		return Record{}, false, err
	}

	rec, stored, created, err := s.Store.CreateOrGet(ctx, Record{Intent: in, MandateVersion: m.Version}, hash)
	if err != nil {
		return Record{}, false, err
	}
	if !created && stored != hash { // lost a race to a different request with the same key
		return Record{}, false, ErrKeyReused
	}
	return rec, created, nil
}

// Get returns an intent to the agent that made it. Others see not found.
func (s *Service) Get(ctx context.Context, agentID, id string) (Record, error) {
	rec, err := s.Store.Get(ctx, id)
	if err != nil {
		return Record{}, err
	}
	if rec.AgentID != agentID {
		return Record{}, ErrNotFound
	}
	return rec, nil
}

func newID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("crypto/rand: %v", err))
	}
	return "int_" + hex.EncodeToString(b[:])
}
