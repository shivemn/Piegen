// Package merchants knows each payee's real category. Mandates may allow a
// category of merchant (say, any grocery), so the category must come from
// the rail's merchant registry, never from the agent: an agent told to pay
// "refund@scam" can just as easily be told to call it a grocery.
package merchants

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/shivemn/piegen/gateway/internal/rail"
)

// Directory caches the rail's merchant list.
type Directory struct {
	Source rail.Directory
	TTL    time.Duration // how long a list is used (default 5 minutes)
	// MissRefresh is how soon an unknown payee may trigger a fresh list
	// (default 30 s), so a new merchant shows up without a list per payment.
	MissRefresh time.Duration
	Now         func() time.Time

	mu      sync.Mutex
	byVPA   map[string]string
	fetched time.Time
}

// Category returns the payee's category, and false if the rail doesn't
// know the payee. With no list at all (the rail is down), it returns the
// error: callers treat that as "unknown", so category rules can't allow.
func (d *Directory) Category(ctx context.Context, vpa string) (string, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	key := strings.ToLower(vpa)
	if d.byVPA == nil || now.Sub(d.fetched) > posD(d.TTL, 5*time.Minute) {
		if err := d.refresh(ctx, now); err != nil && d.byVPA == nil {
			return "", false, err
		}
	}
	cat, ok := d.byVPA[key]
	if !ok && now.Sub(d.fetched) > posD(d.MissRefresh, 30*time.Second) {
		if err := d.refresh(ctx, now); err == nil {
			cat, ok = d.byVPA[key]
		}
	}
	return cat, ok, nil
}

func (d *Directory) refresh(ctx context.Context, now time.Time) error {
	list, err := d.Source.Payees(ctx)
	if err != nil {
		return err
	}
	m := make(map[string]string, len(list))
	for _, p := range list {
		m[strings.ToLower(p.VPA)] = p.Category
	}
	d.byVPA, d.fetched = m, now
	return nil
}

func (d *Directory) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

func posD(v, def time.Duration) time.Duration {
	if v > 0 {
		return v
	}
	return def
}

// Static is a fixed directory, for tests and for rails with no registry.
type Static map[string]string

func (s Static) Category(_ context.Context, vpa string) (string, bool, error) {
	c, ok := s[strings.ToLower(vpa)]
	return c, ok, nil
}
