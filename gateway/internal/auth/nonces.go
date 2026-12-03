package auth

import (
	"context"
	"sync"
	"time"
)

// MemoryNonces is an in-process NonceStore. It is correct for one gateway
// instance; with several, use the Redis store (task 16) so every instance
// sees every nonce.
type MemoryNonces struct {
	Now func() time.Time

	mu      sync.Mutex
	seen    map[string]time.Time // keyID + "\x00" + nonce -> expiry
	inserts int
}

// Remember records the nonce and reports whether it was new.
func (m *MemoryNonces) Remember(_ context.Context, keyID, nonce string, ttl time.Duration) (bool, error) {
	now := time.Now()
	if m.Now != nil {
		now = m.Now()
	}
	k := keyID + "\x00" + nonce

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.seen == nil {
		m.seen = map[string]time.Time{}
	}
	if exp, ok := m.seen[k]; ok && now.Before(exp) {
		return false, nil
	}
	m.seen[k] = now.Add(ttl)

	// Sweep expired entries now and then, so memory stays bounded.
	m.inserts++
	if m.inserts%1024 == 0 {
		for key, exp := range m.seen {
			if !now.Before(exp) {
				delete(m.seen, key)
			}
		}
	}
	return true, nil
}

// Len reports how many nonces are held (for tests and metrics).
func (m *MemoryNonces) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.seen)
}
