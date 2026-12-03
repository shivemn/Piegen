package mandates

import (
	"context"
	"crypto/ed25519"
	"slices"
	"sync"

	"github.com/shivemn/piegen/gateway/internal/domain"
)

// MemStore is an in-memory Store for tests and local experiments.
type MemStore struct {
	mu       sync.Mutex
	Users    map[string]ed25519.PublicKey
	Agents   map[string]string // agent -> user
	versions map[string][]domain.Mandate
}

func NewMemStore() *MemStore {
	return &MemStore{Users: map[string]ed25519.PublicKey{}, Agents: map[string]string{}, versions: map[string][]domain.Mandate{}}
}

func (s *MemStore) UserPublicKey(_ context.Context, userID string) (ed25519.PublicKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k, ok := s.Users[userID]
	if !ok {
		return nil, ErrNotFound
	}
	return k, nil
}

func (s *MemStore) AgentOwner(_ context.Context, agentID string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.Agents[agentID]
	if !ok {
		return "", ErrNotFound
	}
	return u, nil
}

func (s *MemStore) Latest(_ context.Context, id string) (domain.Mandate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	vs := s.versions[id]
	if len(vs) == 0 {
		return domain.Mandate{}, ErrNotFound
	}
	return clone(vs[len(vs)-1]), nil
}

func (s *MemStore) Create(_ context.Context, m domain.Mandate) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.versions[m.ID]) > 0 {
		return ErrVersion
	}
	s.versions[m.ID] = []domain.Mandate{clone(m)}
	return nil
}

func (s *MemStore) Supersede(_ context.Context, next domain.Mandate) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	vs := s.versions[next.ID]
	if len(vs) == 0 || vs[len(vs)-1].Version != next.Version-1 {
		return ErrVersion
	}
	if vs[len(vs)-1].Status == domain.MandateActive {
		vs[len(vs)-1].Status = domain.MandateSuperseded
	}
	s.versions[next.ID] = append(vs, clone(next))
	return nil
}

func (s *MemStore) SetStatus(_ context.Context, id string, version int, from, to domain.MandateStatus) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.versions[id] {
		v := &s.versions[id][i]
		if v.Version == version && v.Status == from {
			v.Status = to
			return true, nil
		}
	}
	return false, nil
}

func clone(m domain.Mandate) domain.Mandate {
	m.AllowedPayees = slices.Clone(m.AllowedPayees)
	m.AllowedCategories = slices.Clone(m.AllowedCategories)
	m.Signature = slices.Clone(m.Signature)
	return m
}
