package budget

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/shivemn/piegen/gateway/internal/domain"
)

// Every test runs against miniredis. Set PIEGEN_TEST_REDIS_URL (for example
// redis://localhost:6379/15) to run them against a real Redis or Valkey too.
// That database is flushed.
func backends(t *testing.T) map[string]redis.UniversalClient {
	t.Helper()
	out := map[string]redis.UniversalClient{}
	m := miniredis.RunT(t)
	out["miniredis"] = redis.NewClient(&redis.Options{Addr: m.Addr()})
	if url := os.Getenv("PIEGEN_TEST_REDIS_URL"); url != "" {
		opt, err := redis.ParseURL(url)
		if err != nil {
			t.Fatal(err)
		}
		c := redis.NewClient(opt)
		if err := c.FlushDB(context.Background()).Err(); err != nil {
			t.Fatal(err)
		}
		out["redis"] = c
	}
	for _, c := range out {
		t.Cleanup(func() { c.Close() })
	}
	return out
}

// clock is a fake time source the tests move by hand.
type clock struct{ ms atomic.Int64 }

func newClock() *clock {
	c := &clock{}
	c.ms.Store(time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC).UnixMilli())
	return c
}
func (c *clock) now() time.Time      { return time.UnixMilli(c.ms.Load()) }
func (c *clock) add(d time.Duration) { c.ms.Add(d.Milliseconds()) }

// each runs fn once per backend with fresh Budgets and a fresh clock.
func each(t *testing.T, cfg Config, fn func(t *testing.T, b *Budgets, c *clock)) {
	for name, rdb := range backends(t) {
		t.Run(name, func(t *testing.T) {
			rdb.FlushDB(context.Background())
			b, c := New(rdb, cfg), newClock()
			b.Now = c.now
			fn(t, b, c)
		})
	}
}

var ctx = context.Background()

// hold builds a request: agent agt_a, mandate man_1, cap ₹10.
func hold(n int, paise int64) Hold {
	return Hold{
		AgentID: "agt_a", IdempotencyKey: fmt.Sprintf("key-%d", n), MandateID: "man_1",
		IntentID: fmt.Sprintf("int_%d", n), Amount: domain.Money(paise), Cap: domain.Rupees(10),
	}
}

func reserve(t *testing.T, b *Budgets, h Hold, want Outcome, wantRemaining int64) Result {
	t.Helper()
	r, err := b.Reserve(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	if r.Outcome != want || r.Remaining != domain.Money(wantRemaining) {
		t.Fatalf("reserve %s %d: got %s remaining %d, want %s remaining %d",
			h.IntentID, h.Amount, r.Outcome, r.Remaining, want, wantRemaining)
	}
	return r
}

func state(t *testing.T, b *Budgets, wantSpent, wantHeld int64) {
	t.Helper()
	s, h, err := b.State(ctx, "man_1")
	if err != nil {
		t.Fatal(err)
	}
	if s != domain.Money(wantSpent) || h != domain.Money(wantHeld) {
		t.Fatalf("state: spent %d held %d, want %d and %d", s, h, wantSpent, wantHeld)
	}
}

func TestCapEdges(t *testing.T) {
	each(t, Config{RateLimit: 100}, func(t *testing.T, b *Budgets, c *clock) {
		reserve(t, b, hold(1, 400), Held, 600)
		reserve(t, b, hold(2, 601), OverBudget, 600) // one paisa too many
		reserve(t, b, hold(3, 600), Held, 0)         // exactly the rest
		r := reserve(t, b, hold(4, 1), OverBudget, 0)
		if r.Reason() != domain.ReasonOverBudget {
			t.Fatalf("reason %q", r.Reason())
		}
		state(t, b, 0, 1000)
	})
}

func TestWholeCapInOnePayment(t *testing.T) {
	each(t, Config{}, func(t *testing.T, b *Budgets, c *clock) {
		reserve(t, b, hold(1, 1001), OverBudget, 1000)
		reserve(t, b, hold(2, 1000), Held, 0)
	})
}

func TestZeroCapRefusesEverything(t *testing.T) {
	each(t, Config{}, func(t *testing.T, b *Budgets, c *clock) {
		h := hold(1, 1)
		h.Cap = 0
		reserve(t, b, h, OverBudget, 0)
	})
}

func TestSpentCountsAgainstTheCap(t *testing.T) {
	each(t, Config{}, func(t *testing.T, b *Budgets, c *clock) {
		reserve(t, b, hold(1, 700), Held, 300)
		if o, spent, _ := b.Settle(ctx, "man_1", "int_1", 700); o != Settled || spent != 700 {
			t.Fatalf("settle: %s spent %d", o, spent)
		}
		reserve(t, b, hold(2, 301), OverBudget, 300)
		reserve(t, b, hold(3, 300), Held, 0)
		state(t, b, 700, 300)
	})
}

func TestRetryGetsTheFirstAnswer(t *testing.T) {
	each(t, Config{}, func(t *testing.T, b *Budgets, c *clock) {
		first := reserve(t, b, hold(1, 400), Held, 600)
		again := reserve(t, b, hold(1, 400), Held, 600)
		if first.Replay || !again.Replay || again.IntentID != "int_1" {
			t.Fatalf("first %+v, again %+v", first, again)
		}
		state(t, b, 0, 400) // held once

		// The same key with a different body still returns the first answer;
		// the caller compares IntentID to spot a reused key.
		other := hold(1, 900)
		other.IntentID = "int_other"
		if r := reserve(t, b, other, Held, 600); r.IntentID != "int_1" {
			t.Fatalf("replay intent %q", r.IntentID)
		}

		// A refusal is a final answer too.
		reserve(t, b, hold(2, 5000), OverBudget, 600)
		reserve(t, b, hold(2, 5000), OverBudget, 600)
	})
}

func TestSamePaymentUnderTwoKeysHoldsOnce(t *testing.T) {
	each(t, Config{}, func(t *testing.T, b *Budgets, c *clock) {
		reserve(t, b, hold(1, 400), Held, 600)
		h := hold(1, 400)
		h.IdempotencyKey = "another-key"
		if r := reserve(t, b, h, Held, 600); !r.Replay {
			t.Fatal("want replay")
		}
		state(t, b, 0, 400)
	})
}

func TestRateLimitWindow(t *testing.T) {
	each(t, Config{RateLimit: 3, RateWindow: time.Minute}, func(t *testing.T, b *Budgets, c *clock) {
		for i := 1; i <= 3; i++ {
			reserve(t, b, hold(i, 10), Held, 1000-int64(i)*10)
			c.add(10 * time.Second)
		}
		r := reserve(t, b, hold(4, 10), RateLimited, 0)
		if r.RetryAfter != 30*time.Second || r.Reason() != domain.ReasonRateLimited {
			t.Fatalf("retry after %v, reason %q", r.RetryAfter, r.Reason())
		}

		// Not stored: once the first attempt leaves the window, the same key passes.
		c.add(30*time.Second - time.Millisecond)
		reserve(t, b, hold(4, 10), RateLimited, 0)
		c.add(time.Millisecond)
		reserve(t, b, hold(4, 10), Held, 960)
	})
}

func TestRefusedAttemptsStillCountTowardTheRate(t *testing.T) {
	each(t, Config{RateLimit: 2}, func(t *testing.T, b *Budgets, c *clock) {
		reserve(t, b, hold(1, 5000), OverBudget, 1000)
		reserve(t, b, hold(2, 5000), OverBudget, 1000)
		reserve(t, b, hold(3, 10), RateLimited, 0)
	})
}

func TestRateLimitIsPerAgent(t *testing.T) {
	each(t, Config{RateLimit: 1}, func(t *testing.T, b *Budgets, c *clock) {
		reserve(t, b, hold(1, 10), Held, 990)
		h := hold(2, 10)
		h.AgentID = "agt_b"
		reserve(t, b, h, Held, 980)
	})
}

func TestExpiredHoldFreesTheBudget(t *testing.T) {
	each(t, Config{HoldTTL: 15 * time.Minute}, func(t *testing.T, b *Budgets, c *clock) {
		reserve(t, b, hold(1, 1000), Held, 0)
		c.add(15*time.Minute - time.Millisecond)
		state(t, b, 0, 1000)
		c.add(time.Millisecond)
		state(t, b, 0, 0)
		reserve(t, b, hold(2, 1000), Held, 0)
	})
}

func TestSettle(t *testing.T) {
	each(t, Config{}, func(t *testing.T, b *Budgets, c *clock) {
		reserve(t, b, hold(1, 400), Held, 600)
		reserve(t, b, hold(2, 300), Held, 300)

		check := func(intent string, want Outcome, wantSpent int64) {
			t.Helper()
			o, spent, err := b.Settle(ctx, "man_1", intent, 400)
			if err != nil || o != want || spent != domain.Money(wantSpent) {
				t.Fatalf("settle %s: %s spent %d err %v, want %s spent %d", intent, o, spent, err, want, wantSpent)
			}
		}
		check("int_1", Settled, 400)
		check("int_1", AlreadySettled, 400) // duplicate webhook
		state(t, b, 400, 300)

		// int_2's hold expires before the rail confirms; it is still counted, once.
		c.add(time.Hour)
		check("int_2", SettledWithoutHold, 800)
		check("int_2", AlreadySettled, 800)
		state(t, b, 800, 0)
	})
}

func TestUnspend(t *testing.T) {
	each(t, Config{}, func(t *testing.T, b *Budgets, c *clock) {
		reserve(t, b, hold(1, 400), Held, 600)
		reserve(t, b, hold(2, 300), Held, 300)
		b.Settle(ctx, "man_1", "int_1", 400)
		b.Settle(ctx, "man_1", "int_2", 300)
		state(t, b, 700, 0)

		check := func(intent string, want Outcome, wantAmt int64) {
			t.Helper()
			o, amt, err := b.Unspend(ctx, "man_1", intent)
			if err != nil || o != want || amt != domain.Money(wantAmt) {
				t.Fatalf("unspend %s: %s %d %v, want %s %d", intent, o, amt, err, want, wantAmt)
			}
		}
		check("int_1", Unspent, 400)
		check("int_1", AlreadyUnspent, 0) // duplicate refund webhook
		check("int_9", NotSettled, 0)
		state(t, b, 300, 0)

		// A late copy of the payment's settlement can't count it again.
		if o, spent, _ := b.Settle(ctx, "man_1", "int_1", 400); o != AlreadySettled || spent != 300 {
			t.Fatalf("settle after unspend: %s %d", o, spent)
		}
		// The money given back can be spent again.
		reserve(t, b, hold(3, 700), Held, 0)
	})
}

func TestRelease(t *testing.T) {
	each(t, Config{}, func(t *testing.T, b *Budgets, c *clock) {
		reserve(t, b, hold(1, 400), Held, 600)
		reserve(t, b, hold(2, 100), Held, 500)
		if o, amt, _ := b.Release(ctx, "man_1", "int_1"); o != Released || amt != 400 {
			t.Fatalf("release: %s %d", o, amt)
		}
		if o, _, _ := b.Release(ctx, "man_1", "int_1"); o != NoHold {
			t.Fatalf("second release: %s", o)
		}
		b.Settle(ctx, "man_1", "int_2", 100)
		if o, _, _ := b.Release(ctx, "man_1", "int_2"); o != NoHold {
			t.Fatalf("release after settle: %s", o)
		}
		state(t, b, 100, 0)
	})
}

// The cap must hold however many payments race for it.
func TestConcurrentReservesNeverOverspend(t *testing.T) {
	each(t, Config{RateLimit: 1000}, func(t *testing.T, b *Budgets, c *clock) {
		var held atomic.Int64
		var wg sync.WaitGroup
		for i := range 50 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r, err := b.Reserve(ctx, hold(i, 100))
				if err != nil {
					t.Error(err)
					return
				}
				if r.Outcome == Held {
					held.Add(1)
				}
			}()
		}
		wg.Wait()
		if held.Load() != 10 {
			t.Fatalf("%d payments held, want 10", held.Load())
		}
		state(t, b, 0, 1000)
	})
}

func TestBadInput(t *testing.T) {
	b := New(redis.NewClient(&redis.Options{Addr: "127.0.0.1:1"}), Config{})
	bad := []func(*Hold){
		func(h *Hold) { h.Amount = 0 },
		func(h *Hold) { h.Amount = -1 },
		func(h *Hold) { h.Amount = MaxAmount + 1 },
		func(h *Hold) { h.Cap = -1 },
		func(h *Hold) { h.MandateID = "man_{x}" },
		func(h *Hold) { h.IdempotencyKey = "" },
	}
	for i, change := range bad {
		h := hold(1, 100)
		change(&h)
		if _, err := b.Reserve(ctx, h); !errors.Is(err, ErrInvalid) {
			t.Errorf("case %d: err %v", i, err)
		}
	}
	if _, _, err := b.Settle(ctx, "man_1", "int_1", 0); !errors.Is(err, ErrInvalid) {
		t.Errorf("settle zero: %v", err)
	}
	if _, _, err := b.Release(ctx, "man_1", ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("release without intent: %v", err)
	}
}

// One reserve round trip. Meaningful only against a real Redis
// (PIEGEN_TEST_REDIS_URL); miniredis interprets Lua slowly.
func BenchmarkReserve(b *testing.B) {
	opt := &redis.Options{Addr: miniredis.RunT(b).Addr()}
	if url := os.Getenv("PIEGEN_TEST_REDIS_URL"); url != "" {
		var err error
		if opt, err = redis.ParseURL(url); err != nil {
			b.Fatal(err)
		}
	}
	rdb := redis.NewClient(opt)
	defer rdb.Close()
	bud := New(rdb, Config{RateLimit: 1 << 30})
	h := hold(0, 1)
	h.Cap = MaxAmount
	i := 0
	for b.Loop() {
		i++
		h.IdempotencyKey, h.IntentID = fmt.Sprint("k", i), fmt.Sprint("int_", i)
		if _, err := bud.Reserve(ctx, h); err != nil {
			b.Fatal(err)
		}
	}
}

func redisZ(at time.Time, member string) redis.Z {
	return redis.Z{Score: float64(at.UnixMilli()), Member: member}
}

// cmd gives tests direct access to the Redis behind b.
func cmd(b *Budgets) redis.Cmdable { return b.rdb.(redis.Cmdable) }
