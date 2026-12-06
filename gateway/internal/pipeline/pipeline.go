// Package pipeline decides each payment: policy, then budget, then risk.
// The cheapest, most certain check runs first and a deny stops the rest.
//
// The pipeline fails closed: if a check can't answer (Redis down, policy
// error), Decide returns an error, nothing is recorded and the payment stays
// "received", so no money moves. A retry with the same idempotency key, or
// the reconciler, runs it again. Every step is safe to repeat: the policy is
// pure, the budget hold is idempotent on the key, and recording only happens
// once.
package pipeline

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/shivemn/piegen/gateway/internal/budget"
	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/intents"
	"github.com/shivemn/piegen/gateway/internal/policy"
	"github.com/shivemn/piegen/gateway/internal/risk"
)

// ErrNoDecision means the payment hasn't been decided yet.
var ErrNoDecision = errors.New("pipeline: no decision yet")

// Agents looks up an agent.
type Agents interface {
	Agent(ctx context.Context, id string) (domain.Agent, error)
}

// Mandates looks up the exact mandate version a payment was made against.
type Mandates interface {
	Version(ctx context.Context, id string, version int) (domain.Mandate, error)
}

// Policy evaluates the rules.
type Policy interface {
	Decide(ctx context.Context, in policy.Input) (policy.Decision, error)
}

// Budget holds and releases money.
type Budget interface {
	Reserve(ctx context.Context, h budget.Hold) (budget.Result, error)
	Release(ctx context.Context, mandateID, intentID string) (budget.Outcome, domain.Money, error)
}

// Merchants gives each payee's verified category (merchants.Directory).
type Merchants interface {
	Category(ctx context.Context, vpa string) (category string, known bool, err error)
}

// History lists an agent's recent payments that moved or are moving money.
type History interface {
	Recent(ctx context.Context, agentID, exceptIntentID string, since time.Time) ([]policy.Recent, error)
}

// Recorder stores decisions.
type Recorder interface {
	// Record stores d and moves the payment out of "received" in one
	// transaction. If the payment was already decided, it changes nothing
	// and returns the stored record and decision with fresh = false.
	Record(ctx context.Context, rec intents.Record, d domain.Decision) (intents.Record, domain.Decision, bool, error)
	// Decision returns the stored decision, or ErrNoDecision.
	Decision(ctx context.Context, intentID string) (domain.Decision, error)
}

// Span times one step.
type Span struct {
	Name  string
	Dur   time.Duration
	Start time.Time
}

// Result is a decided payment.
type Result struct {
	Record   intents.Record
	Decision domain.Decision
	Spans    []Span // empty when the decision was made earlier
	Fresh    bool   // this call made the decision
}

// Pipeline wires the checks together.
type Pipeline struct {
	Agents     Agents
	Mandates   Mandates
	Policy     Policy
	Budget     Budget
	Risk       risk.Scorer
	Thresholds risk.Thresholds
	Recorder   Recorder
	// Merchants supplies the payee's real category; without it, no payment
	// is ever allowed by category (the agent's claim is never used).
	Merchants Merchants
	// History, if set, gives the policy the agent's payments of the last
	// RecentWindow (default 10 minutes), against split payments and loops.
	History      History
	RecentWindow time.Duration
	// Fatigue, if set, limits how often one agent may ask for approval
	// (fatigue.Guard). Over the limit, the payment is denied and the
	// recorder suspends the agent.
	Fatigue interface {
		Allow(ctx context.Context, agentID, intentID string, now time.Time) (bool, error)
	}
	Now func() time.Time
	Log *slog.Logger
}

// Decide runs the checks for a payment that is still "received", or returns
// the stored decision for one that isn't.
func (p *Pipeline) Decide(ctx context.Context, rec intents.Record) (Result, error) {
	if rec.State != domain.StateReceived {
		d, err := p.Recorder.Decision(ctx, rec.ID)
		if err != nil {
			return Result{}, err
		}
		return Result{Record: rec, Decision: d}, nil
	}

	start := p.now()
	var spans []Span
	step := func(name string, t0 time.Time) { spans = append(spans, Span{name, time.Since(t0), t0}) }

	t0 := time.Now()
	agent, err := p.Agents.Agent(ctx, rec.AgentID)
	if err != nil {
		return Result{}, fmt.Errorf("pipeline: load agent: %w", err)
	}
	mandate, err := p.Mandates.Version(ctx, rec.MandateID, rec.MandateVersion)
	if err != nil {
		return Result{}, fmt.Errorf("pipeline: load mandate: %w", err)
	}
	step("load", t0)

	// What the policy sees: the payee's real category, not the agent's
	// claim, and the agent's recent payments.
	t0 = time.Now()
	payment, mismatch := rec.Intent, false
	payment.Category = ""
	if p.Merchants != nil {
		cat, known, err := p.Merchants.Category(ctx, rec.PayeeVPA)
		if err != nil {
			p.log().Warn("merchant directory unavailable; no category can allow this payment", "intent", rec.ID, "err", err)
		}
		if known {
			payment.Category = cat
			mismatch = rec.Category != "" && !strings.EqualFold(rec.Category, cat)
		}
	}
	var recent []policy.Recent
	if p.History != nil {
		window := p.RecentWindow
		if window <= 0 {
			window = 10 * time.Minute
		}
		if recent, err = p.History.Recent(ctx, rec.AgentID, rec.ID, start.Add(-window)); err != nil {
			return Result{}, fmt.Errorf("pipeline: recent payments: %w", err)
		}
	}
	step("context", t0)

	// 1. Policy: is this payment allowed at all?
	t0 = time.Now()
	pol, err := p.Policy.Decide(ctx, policy.Input{Now: start, Agent: agent, Mandate: mandate, Payment: payment, Recent: recent})
	if err != nil {
		return Result{}, fmt.Errorf("pipeline: %w", err)
	}
	step("policy", t0)

	d := domain.Decision{
		IntentID: rec.ID, Verdict: pol.Verdict, PolicyVersion: pol.PolicyVersion, ModelVersion: "skipped",
	}
	d.Reasons = append(d.Reasons, pol.Reasons...)
	if mismatch {
		// An agent that misnames a payee's category has been told to, or is lying.
		d.Verdict = domain.VerdictDeny
		d.Reasons = append(d.Reasons, domain.ReasonCategoryMismatch)
	}

	// 2. Budget: hold the money, within the rate limit.
	held := false
	if d.Verdict != domain.VerdictDeny {
		t0 = time.Now()
		res, err := p.Budget.Reserve(ctx, budget.Hold{
			AgentID: rec.AgentID, IdempotencyKey: rec.IdempotencyKey, MandateID: rec.MandateID,
			IntentID: rec.ID, Amount: rec.Amount, Cap: mandate.TotalCap,
		})
		if err != nil {
			return Result{}, fmt.Errorf("pipeline: %w", err)
		}
		if res.IntentID != "" && res.IntentID != rec.ID {
			return Result{}, fmt.Errorf("pipeline: budget key %q belongs to intent %s", rec.IdempotencyKey, res.IntentID)
		}
		step("budget", t0)
		if r := res.Reason(); r != "" {
			d.Verdict = domain.VerdictDeny
			d.Reasons = append(d.Reasons, r)
		}
		held = res.Outcome == budget.Held
	}

	// 3. Risk: does this look like the agent's normal behaviour? A scorer
	// failure never allows: it sends the payment to a human instead.
	if d.Verdict != domain.VerdictDeny {
		t0 = time.Now()
		sc, err := p.Risk.Score(ctx, risk.Input{Now: start, Agent: agent, Mandate: mandate, Payment: rec.Intent})
		var v domain.Verdict
		var r domain.Reason
		if err != nil {
			p.log().Warn("risk scorer failed; asking for approval", "intent", rec.ID, "err", err)
			v, r = domain.VerdictRequireApproval, domain.ReasonRiskUnavailable
			d.ModelVersion = "unavailable"
		} else {
			d.RiskScore, d.ModelVersion = sc.Value, sc.ModelVersion
			v, r = p.Thresholds.Verdict(sc.Value)
		}
		step("risk", t0)
		d.Verdict = domain.Strictest(d.Verdict, v)
		if r != "" {
			d.Reasons = append(d.Reasons, r)
		}
	}

	// 4. Approval fatigue: an agent that keeps asking for approval is
	// stopped rather than allowed to wear its user down.
	if d.Verdict == domain.VerdictRequireApproval && p.Fatigue != nil {
		ok, err := p.Fatigue.Allow(ctx, rec.AgentID, rec.ID, start)
		if err != nil {
			return Result{}, fmt.Errorf("pipeline: %w", err)
		}
		if !ok {
			d.Verdict = domain.VerdictDeny
			d.Reasons = append(d.Reasons, domain.ReasonApprovalFatigue)
		}
	}

	d.DecidedAt = p.now()
	d.Latency = d.DecidedAt.Sub(start)
	d.Reasons = dedupe(d.Reasons)
	if err := d.Validate(); err != nil {
		return Result{}, fmt.Errorf("pipeline: %w", err)
	}

	t0 = time.Now()
	after, stored, fresh, err := p.Recorder.Record(ctx, rec, d)
	if err != nil {
		return Result{}, fmt.Errorf("pipeline: record: %w", err)
	}
	step("record", t0)

	// A refused payment must not keep money held. If this fails the hold
	// still expires on its own, and the reconciler repairs the budget.
	if held && stored.Verdict == domain.VerdictDeny {
		if _, _, err := p.Budget.Release(ctx, rec.MandateID, rec.ID); err != nil {
			p.log().Warn("release after deny failed", "intent", rec.ID, "err", err)
		}
	}
	if !fresh {
		spans = nil
	}
	return Result{Record: after, Decision: stored, Spans: spans, Fresh: fresh}, nil
}

// Decision returns a payment's stored decision, or ErrNoDecision.
func (p *Pipeline) Decision(ctx context.Context, intentID string) (domain.Decision, error) {
	return p.Recorder.Decision(ctx, intentID)
}

func (p *Pipeline) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p *Pipeline) log() *slog.Logger {
	if p.Log != nil {
		return p.Log
	}
	return slog.Default()
}

func dedupe(rs []domain.Reason) []domain.Reason {
	seen := map[domain.Reason]bool{}
	out := rs[:0]
	for _, r := range rs {
		if !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	return out
}
