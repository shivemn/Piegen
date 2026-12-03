// Package mandates creates, versions and revokes the spending mandates users
// sign for their agents. A mandate's terms are only ever accepted together
// with a valid signature over exactly those terms by the owning user.
package mandates

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
)

var (
	ErrNotFound     = errors.New("mandate not found")
	ErrUnknownAgent = errors.New("agent not found for this user")
	ErrBadSignature = errors.New("signature does not match these mandate terms")
	ErrVersion      = errors.New("mandate version conflict")
	ErrNotActive    = errors.New("mandate is not active")
)

var idPattern = regexp.MustCompile(`^man_[A-Za-z0-9_-]{6,64}$`)

// Store persists mandates. Implementations return ErrNotFound and ErrVersion
// from this package.
type Store interface {
	UserPublicKey(ctx context.Context, userID string) (ed25519.PublicKey, error)
	AgentOwner(ctx context.Context, agentID string) (userID string, err error)
	Latest(ctx context.Context, id string) (domain.Mandate, error)
	// Create inserts version 1; ErrVersion if the ID is taken.
	Create(ctx context.Context, m domain.Mandate) error
	// Supersede atomically inserts next and marks next.Version-1 superseded;
	// ErrVersion if next.Version-1 is not the latest version.
	Supersede(ctx context.Context, next domain.Mandate) error
	// SetStatus moves (id, version) from one status to another; false if it was not in `from`.
	SetStatus(ctx context.Context, id string, version int, from, to domain.MandateStatus) (bool, error)
}

// Service applies the rules.
type Service struct {
	Store Store
	Now   func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// SigningBytes fills in the signer and returns the bytes the user must sign.
// The dashboard calls this through the API so it never has to rebuild the
// canonical encoding itself.
func SigningBytes(userID string, m domain.Mandate) []byte {
	m.UserID = userID
	return m.SigningBytes()
}

// Create accepts version 1 of a new mandate signed by userID.
func (s *Service) Create(ctx context.Context, userID string, m domain.Mandate) (domain.Mandate, error) {
	if m.Version != 1 {
		return domain.Mandate{}, fmt.Errorf("%w: a new mandate starts at version 1", ErrVersion)
	}
	m.UserID = userID
	if err := s.check(ctx, userID, m); err != nil {
		return domain.Mandate{}, err
	}
	m.Status = domain.MandateActive
	if err := s.Store.Create(ctx, m); err != nil {
		return domain.Mandate{}, err
	}
	return m, nil
}

// NewVersion replaces the latest version with a newly signed one. The agent
// cannot change: a mandate for another agent is a new mandate.
func (s *Service) NewVersion(ctx context.Context, userID string, m domain.Mandate) (domain.Mandate, error) {
	cur, err := s.Get(ctx, userID, m.ID)
	if err != nil {
		return domain.Mandate{}, err
	}
	if m.Version != cur.Version+1 {
		return domain.Mandate{}, fmt.Errorf("%w: latest is v%d, so the next must be v%d", ErrVersion, cur.Version, cur.Version+1)
	}
	if m.AgentID != cur.AgentID {
		return domain.Mandate{}, fmt.Errorf("%w: a new version must keep the same agent", domain.ErrInvalidMandate)
	}
	m.UserID = userID
	if err := s.check(ctx, userID, m); err != nil {
		return domain.Mandate{}, err
	}
	m.Status = domain.MandateActive
	if err := s.Store.Supersede(ctx, m); err != nil {
		return domain.Mandate{}, err
	}
	return m, nil
}

// Revoke ends the active version early.
func (s *Service) Revoke(ctx context.Context, userID, id string) (domain.Mandate, error) {
	cur, err := s.Get(ctx, userID, id)
	if err != nil {
		return domain.Mandate{}, err
	}
	ok, err := s.Store.SetStatus(ctx, cur.ID, cur.Version, domain.MandateActive, domain.MandateRevoked)
	if err != nil {
		return domain.Mandate{}, err
	}
	if !ok {
		return domain.Mandate{}, fmt.Errorf("%w: it is %s", ErrNotActive, cur.Status)
	}
	cur.Status = domain.MandateRevoked
	return cur, nil
}

// Get returns the latest version, only to its owner. Another user's mandate
// is reported as not found, so IDs cannot be probed.
func (s *Service) Get(ctx context.Context, userID, id string) (domain.Mandate, error) {
	m, err := s.Store.Latest(ctx, id)
	if err != nil {
		return domain.Mandate{}, err
	}
	if m.UserID != userID {
		return domain.Mandate{}, ErrNotFound
	}
	return m, nil
}

// check runs every rule a signed version must pass, cheapest first.
func (s *Service) check(ctx context.Context, userID string, m domain.Mandate) error {
	if !idPattern.MatchString(m.ID) {
		return fmt.Errorf("%w: id must look like man_ followed by 6-64 letters, digits, _ or -", domain.ErrInvalidMandate)
	}
	if err := m.Validate(); err != nil {
		return err
	}
	if !m.ValidUntil.After(s.now()) {
		return fmt.Errorf("%w: valid_until is in the past", domain.ErrInvalidMandate)
	}
	owner, err := s.Store.AgentOwner(ctx, m.AgentID)
	if errors.Is(err, ErrNotFound) || (err == nil && owner != userID) {
		return ErrUnknownAgent
	}
	if err != nil {
		return err
	}
	pub, err := s.Store.UserPublicKey(ctx, userID)
	if err != nil {
		return err
	}
	if !m.VerifySignature(pub) {
		return ErrBadSignature
	}
	return nil
}
