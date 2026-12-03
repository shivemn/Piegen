package budget

import (
	"testing"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
)

func TestRebuildAfterTheKeysAreLost(t *testing.T) {
	each(t, Config{HoldTTL: 15 * time.Minute}, func(t *testing.T, b *Budgets, c *clock) {
		reserve(t, b, hold(1, 300), Held, 700)
		b.Settle(ctx, "man_1", "int_1", 300)
		reserve(t, b, hold(2, 200), Held, 500)
		cmd(b).Del(ctx, budgetKey("man_1"), holdsKey("man_1"))
		state(t, b, 0, 0) // gone

		snap := Snapshot{
			Taken:   c.now(),
			Settled: map[string]domain.Money{"int_1": 300},
			Holds:   []SnapshotHold{{IntentID: "int_2", Amount: 200, Expires: c.now().Add(10 * time.Minute)}},
		}
		if s, h, err := b.Rebuild(ctx, "man_1", snap); err != nil || s != 300 || h != 200 {
			t.Fatalf("rebuild: %d %d %v", s, h, err)
		}
		state(t, b, 300, 200)
		reserve(t, b, hold(3, 501), OverBudget, 500) // the cap counts everything again

		// Settle markers came back too: a late duplicate webhook changes nothing.
		if o, spent, _ := b.Settle(ctx, "man_1", "int_1", 300); o != AlreadySettled || spent != 300 {
			t.Fatalf("settle again: %s %d", o, spent)
		}
		// And the restored hold still expires on time.
		c.add(10 * time.Minute)
		state(t, b, 300, 0)
	})
}

func TestRebuildKeepsHoldsPostgresCantSeeYet(t *testing.T) {
	each(t, Config{HoldTTL: 15 * time.Minute}, func(t *testing.T, b *Budgets, c *clock) {
		snapAt := c.now()
		reserve(t, b, hold(1, 100), Held, 900) // being decided: "received" in the snapshot
		c.add(time.Second)
		reserve(t, b, hold(2, 50), Held, 850) // placed after the snapshot was read
		h3 := hold(3, 400)
		reserve(t, b, h3, Held, 450) // stale: Postgres says it failed, so it's in no list

		// Only a hold placed after the snapshot survives without being listed;
		// make int_3 look older than the snapshot.
		cmd(b).ZAdd(ctx, holdsKey("man_1"), redisZ(snapAt.Add(-time.Second).Add(15*time.Minute), "int_3"))

		snap := Snapshot{Taken: snapAt, InFlight: []string{"int_1"}}
		if s, h, err := b.Rebuild(ctx, "man_1", snap); err != nil || s != 0 || h != 150 {
			t.Fatalf("rebuild: %d %d %v", s, h, err)
		}
	})
}

func TestRebuildDropsExpiredAndSettledHolds(t *testing.T) {
	each(t, Config{}, func(t *testing.T, b *Budgets, c *clock) {
		snap := Snapshot{
			Taken:   c.now(),
			Settled: map[string]domain.Money{"int_1": 300},
			Holds: []SnapshotHold{
				{IntentID: "int_1", Amount: 300, Expires: c.now().Add(time.Minute)}, // settled wins
				{IntentID: "int_2", Amount: 200, Expires: c.now()},                  // already expired
				{IntentID: "int_3", Amount: 100, Expires: c.now().Add(time.Minute)},
			},
		}
		if s, h, err := b.Rebuild(ctx, "man_1", snap); err != nil || s != 300 || h != 100 {
			t.Fatalf("rebuild: %d %d %v", s, h, err)
		}
		if snap.Spent() != 300 || snap.Held(c.now()) != 400 {
			t.Fatalf("snapshot totals %d %d", snap.Spent(), snap.Held(c.now()))
		}
	})
}
