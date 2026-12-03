package budget

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/shivemn/piegen/gateway/internal/domain"
)

// Snapshot is a mandate's money as Postgres records it.
type Snapshot struct {
	Taken    time.Time               // when Postgres was read
	Settled  map[string]domain.Money // intent -> amount paid
	Holds    []SnapshotHold          // payments that still hold money
	InFlight []string                // payments still being decided ("received")
}

// SnapshotHold is one payment holding money until Expires.
type SnapshotHold struct {
	IntentID string
	Amount   domain.Money
	Expires  time.Time
}

// Spent is the total settled.
func (s Snapshot) Spent() domain.Money {
	var t domain.Money
	for _, a := range s.Settled {
		t += a
	}
	return t
}

// Held is the total of holds that haven't expired at now.
func (s Snapshot) Held(now time.Time) domain.Money {
	var t domain.Money
	for _, h := range s.Holds {
		if h.Expires.After(now) {
			t += h.Amount
		}
	}
	return t
}

var rebuildScript = redis.NewScript(mustRead("lua/rebuild.lua"))

// HoldTTL is how long a new hold lasts.
func (b *Budgets) HoldTTL() time.Duration { return b.cfg.HoldTTL }

// Rebuild replaces a mandate's budget in Redis with the snapshot, keeping
// holds the snapshot can't know about (see lua/rebuild.lua).
func (b *Budgets) Rebuild(ctx context.Context, mandateID string, s Snapshot) (spent, held domain.Money, err error) {
	if err := checkMandate(mandateID); err != nil {
		return 0, 0, err
	}
	total := s.Spent()
	if err := checkAmount("spent", total, true); err != nil {
		return 0, 0, err
	}

	ids := make([]string, 0, len(s.Settled))
	for id := range s.Settled {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	args := []any{b.nowMS(), s.Taken.UnixMilli(), b.cfg.HoldTTL.Milliseconds(), int64(total), len(ids)}
	for _, id := range ids {
		args = append(args, id, int64(s.Settled[id]))
	}
	args = append(args, len(s.Holds))
	for _, h := range s.Holds {
		args = append(args, h.IntentID, int64(h.Amount), h.Expires.UnixMilli())
	}
	args = append(args, len(s.InFlight))
	for _, id := range s.InFlight {
		args = append(args, id)
	}

	v, err := rebuildScript.Run(ctx, b.rdb, []string{budgetKey(mandateID), holdsKey(mandateID)}, args...).Slice()
	if err != nil {
		return 0, 0, fmt.Errorf("budget: rebuild: %w", err)
	}
	if len(v) != 2 {
		return 0, 0, fmt.Errorf("budget: rebuild returned %d values", len(v))
	}
	return domain.Money(toInt(v[0])), domain.Money(toInt(v[1])), nil
}

func mustRead(name string) string {
	b, err := scripts.ReadFile(name)
	if err != nil {
		panic(err)
	}
	return string(b)
}
