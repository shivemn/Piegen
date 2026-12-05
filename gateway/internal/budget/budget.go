// Package budget keeps each mandate's spent and held money, the per-agent
// rate limit and payment idempotency in Redis (or Valkey), using Lua scripts
// so every check-and-hold is atomic under concurrency.
//
// The clock is passed in from Go rather than read inside the scripts, so the
// scripts are deterministic, replicate safely and are easy to test.
//
// Keys: budget:{m} and holds:{m} share the {mandate_id} hash tag, so settle,
// release and state stay in one slot. Reserve also touches idem:{agent}:<key>
// and rate:{agent}, so it needs a single-node Redis (or a cluster with all
// four in one slot); the hosted setup is single-node.
package budget

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/shivemn/piegen/gateway/internal/domain"
)

//go:embed lua/*.lua
var scripts embed.FS

// MaxAmount bounds every amount and cap: ₹1,000 crore, far below 2^53 paise,
// so Lua's double arithmetic stays exact.
const MaxAmount = domain.Money(100_000_000_000_00)

// Outcome is what a script did.
type Outcome string

const (
	Held               Outcome = "held"
	OverBudget         Outcome = "over_budget"
	RateLimited        Outcome = "rate_limited"
	Settled            Outcome = "settled"
	SettledWithoutHold Outcome = "settled_without_hold" // hold had expired; still counted
	AlreadySettled     Outcome = "already_settled"
	Released           Outcome = "released"
	NoHold             Outcome = "no_hold"
	Unspent            Outcome = "unspent"
	AlreadyUnspent     Outcome = "already_unspent"
	NotSettled         Outcome = "not_settled"
)

// Config sets the limits. Zero values take the defaults.
type Config struct {
	RateLimit  int           // payments per agent per window (default 5)
	RateWindow time.Duration // default 1 minute
	HoldTTL    time.Duration // how long a hold waits for settle or release (default 15 minutes)
	IdemTTL    time.Duration // how long a first answer is kept (default 24 hours)
}

func (c Config) withDefaults() Config {
	if c.RateLimit <= 0 {
		c.RateLimit = 5
	}
	if c.RateWindow <= 0 {
		c.RateWindow = time.Minute
	}
	if c.HoldTTL <= 0 {
		c.HoldTTL = 15 * time.Minute
	}
	if c.IdemTTL <= 0 {
		c.IdemTTL = 24 * time.Hour
	}
	return c
}

// Hold asks to reserve Amount against a mandate whose total cap is Cap.
type Hold struct {
	AgentID        string
	IdempotencyKey string
	MandateID      string
	IntentID       string
	Amount         domain.Money
	Cap            domain.Money
}

// Result is the answer to Reserve.
type Result struct {
	Outcome    Outcome
	IntentID   string       // on a replay, the intent that made the first call
	Remaining  domain.Money // left in the budget after this call (never negative)
	RetryAfter time.Duration
	Replay     bool // this is the stored answer to an earlier call
}

// Reason maps a refusal to the decision reason code ("" when held).
func (r Result) Reason() domain.Reason {
	switch r.Outcome {
	case OverBudget:
		return domain.ReasonOverBudget
	case RateLimited:
		return domain.ReasonRateLimited
	}
	return ""
}

// ErrInvalid wraps every input error.
var ErrInvalid = errors.New("budget: invalid input")

// Budgets runs the scripts. It is safe for concurrent use.
type Budgets struct {
	rdb                           redis.Scripter
	cfg                           Config
	reserve, settle, release, get *redis.Script
	unspend                       *redis.Script
	Now                           func() time.Time // replaceable in tests
}

// New loads the scripts. rdb is usually a *redis.Client.
func New(rdb redis.Scripter, cfg Config) *Budgets {
	return &Budgets{
		rdb: rdb, cfg: cfg.withDefaults(), Now: time.Now,
		reserve: load("reserve"), settle: load("settle"),
		release: load("release"), get: load("state"), unspend: load("unspend"),
	}
}

func load(name string) *redis.Script {
	prelude, err1 := scripts.ReadFile("lua/sweep.lua")
	body, err2 := scripts.ReadFile("lua/" + name + ".lua")
	if err := errors.Join(err1, err2); err != nil {
		panic(err) // embedded at build time; can't happen
	}
	return redis.NewScript(string(prelude) + "\n" + string(body))
}

// Reserve checks idempotency, the rate limit and the budget, and places a hold
// if all pass. Refusals are results, not errors.
func (b *Budgets) Reserve(ctx context.Context, h Hold) (Result, error) {
	if h.AgentID == "" || h.IdempotencyKey == "" || h.IntentID == "" {
		return Result{}, fmt.Errorf("%w: agent, idempotency key and intent are required", ErrInvalid)
	}
	if err := checkMandate(h.MandateID); err != nil {
		return Result{}, err
	}
	if err := checkAmount("amount", h.Amount, false); err != nil {
		return Result{}, err
	}
	if err := checkAmount("cap", h.Cap, true); err != nil {
		return Result{}, err
	}
	keys := []string{
		"idem:{" + h.AgentID + "}:" + h.IdempotencyKey,
		"rate:{" + h.AgentID + "}",
		budgetKey(h.MandateID), holdsKey(h.MandateID),
	}
	v, err := b.reserve.Run(ctx, b.rdb, keys,
		b.nowMS(), h.IntentID, int64(h.Amount), int64(h.Cap),
		b.cfg.RateLimit, b.cfg.RateWindow.Milliseconds(),
		b.cfg.HoldTTL.Milliseconds(), b.cfg.IdemTTL.Milliseconds(),
	).Slice()
	if err != nil {
		return Result{}, fmt.Errorf("budget: reserve: %w", err)
	}
	if len(v) != 5 {
		return Result{}, fmt.Errorf("budget: reserve returned %d values", len(v))
	}
	rem := max(domain.Money(toInt(v[2])), 0)
	return Result{
		Outcome: Outcome(toStr(v[0])), IntentID: toStr(v[1]), Remaining: rem,
		RetryAfter: time.Duration(toInt(v[3])) * time.Millisecond, Replay: toInt(v[4]) == 1,
	}, nil
}

// Settle turns a payment's hold into spent money. Calling it again for the
// same intent returns AlreadySettled and changes nothing.
func (b *Budgets) Settle(ctx context.Context, mandateID, intentID string, amount domain.Money) (Outcome, domain.Money, error) {
	if err := checkMandate(mandateID); err != nil {
		return "", 0, err
	}
	if err := checkAmount("amount", amount, false); err != nil {
		return "", 0, err
	}
	v, err := b.run(ctx, b.settle, mandateID, intentID, int64(amount))
	if err != nil {
		return "", 0, fmt.Errorf("budget: settle: %w", err)
	}
	return Outcome(toStr(v[0])), domain.Money(toInt(v[1])), nil
}

// Release frees a payment's hold. It returns NoHold if there was none.
func (b *Budgets) Release(ctx context.Context, mandateID, intentID string) (Outcome, domain.Money, error) {
	if err := checkMandate(mandateID); err != nil {
		return "", 0, err
	}
	v, err := b.run(ctx, b.release, mandateID, intentID)
	if err != nil {
		return "", 0, fmt.Errorf("budget: release: %w", err)
	}
	return Outcome(toStr(v[0])), domain.Money(toInt(v[1])), nil
}

// Unspend gives a refunded payment's money back to its mandate. It returns
// Unspent once; again, or for a payment not settled in Redis, nothing changes.
func (b *Budgets) Unspend(ctx context.Context, mandateID, intentID string) (Outcome, domain.Money, error) {
	if err := checkMandate(mandateID); err != nil {
		return "", 0, err
	}
	v, err := b.run(ctx, b.unspend, mandateID, intentID)
	if err != nil {
		return "", 0, fmt.Errorf("budget: unspend: %w", err)
	}
	return Outcome(toStr(v[0])), domain.Money(toInt(v[1])), nil
}

// State returns spent and currently held money for a mandate.
func (b *Budgets) State(ctx context.Context, mandateID string) (spent, held domain.Money, err error) {
	if err := checkMandate(mandateID); err != nil {
		return 0, 0, err
	}
	v, err := b.run(ctx, b.get, mandateID)
	if err != nil {
		return 0, 0, fmt.Errorf("budget: state: %w", err)
	}
	return domain.Money(toInt(v[0])), domain.Money(toInt(v[1])), nil
}

func (b *Budgets) run(ctx context.Context, s *redis.Script, mandateID string, args ...any) ([]any, error) {
	if len(args) > 0 && args[0] == "" {
		return nil, fmt.Errorf("%w: intent is required", ErrInvalid)
	}
	v, err := s.Run(ctx, b.rdb, []string{budgetKey(mandateID), holdsKey(mandateID)},
		append([]any{b.nowMS()}, args...)...).Slice()
	if err == nil && len(v) != 2 {
		err = fmt.Errorf("script returned %d values", len(v))
	}
	return v, err
}

func (b *Budgets) nowMS() int64 { return b.Now().UnixMilli() }

func budgetKey(m string) string { return "budget:{" + m + "}" }
func holdsKey(m string) string  { return "holds:{" + m + "}" }

func checkMandate(id string) error {
	if id == "" || strings.ContainsAny(id, "{}") {
		return fmt.Errorf("%w: bad mandate id %q", ErrInvalid, id)
	}
	return nil
}

func checkAmount(name string, m domain.Money, zeroOK bool) error {
	if m < 0 || (m == 0 && !zeroOK) || m > MaxAmount {
		return fmt.Errorf("%w: %s %d paise is out of range", ErrInvalid, name, int64(m))
	}
	return nil
}

func toStr(v any) string {
	s, _ := v.(string)
	return s
}

func toInt(v any) int64 {
	n, _ := v.(int64)
	return n
}
