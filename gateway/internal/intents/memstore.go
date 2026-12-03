package intents

import (
	"context"
	"sync"

	"github.com/shivemn/piegen/gateway/internal/domain"
)

// MemStore is an in-memory Store for tests.
type MemStore struct {
	mu       sync.Mutex
	Mandates map[string]domain.Mandate
	byID     map[string]Record
	byKey    map[[2]string]string
	hashes   map[string][32]byte
}

func NewMemStore() *MemStore {
	return &MemStore{Mandates: map[string]domain.Mandate{}, byID: map[string]Record{},
		byKey: map[[2]string]string{}, hashes: map[string][32]byte{}}
}

func (s *MemStore) LatestMandate(_ context.Context, id string) (domain.Mandate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.Mandates[id]
	if !ok {
		return domain.Mandate{}, ErrMandateNotFound
	}
	return m, nil
}

func (s *MemStore) ByKey(_ context.Context, agentID, key string) (Record, [32]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.byKey[[2]string{agentID, key}]
	if !ok {
		return Record{}, [32]byte{}, ErrNotFound
	}
	return s.byID[id], s.hashes[id], nil
}

func (s *MemStore) CreateOrGet(_ context.Context, rec Record, hash [32]byte) (Record, [32]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := [2]string{rec.AgentID, rec.IdempotencyKey}
	if id, ok := s.byKey[k]; ok {
		return s.byID[id], s.hashes[id], false, nil
	}
	s.byKey[k], s.byID[rec.ID], s.hashes[rec.ID] = rec.ID, rec, hash
	return rec, hash, true, nil
}

func (s *MemStore) Get(_ context.Context, id string) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.byID[id]
	if !ok {
		return Record{}, ErrNotFound
	}
	return rec, nil
}

// Count reports how many intents exist (for tests).
func (s *MemStore) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.byID)
}
