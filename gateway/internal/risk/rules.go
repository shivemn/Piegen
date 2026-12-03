package risk

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
)

// RulesVersion is recorded on every decision the rules make.
const RulesVersion = "rules-v1"

// Signals the rules can raise.
const (
	SignalAmountFarAboveUsual = "amount_far_above_usual" // z-score >= 3
	SignalAmountAboveUsual    = "amount_above_usual"     // z-score >= 2
	SignalNewPayee            = "new_payee"              // first payment to this payee from an agent with history
	SignalBurst               = "burst"                  // many attempts in a short window
	SignalBurstMild           = "burst_mild"
	SignalNightTime           = "night_time"          // 00:00 to 06:00 IST
	SignalJustUnderApproval   = "just_under_approval" // 90-100% of the approval threshold
	SignalNearPaymentCap      = "near_payment_cap"    // 95-100% of the per-payment cap
)

// Features is an agent's history as the rules need it.
type Features struct {
	Payments   int     // settled payments on record
	Mean       float64 // their mean amount, paise
	M2         float64 // sum of squared deviations (Welford), paise^2
	KnownPayee bool    // the agent has paid this payee before
	Attempts   int     // payments scored in the burst window, this one included
}

// Std is the sample standard deviation of past amounts.
func (f Features) Std() float64 {
	if f.Payments < 2 {
		return 0
	}
	return math.Sqrt(f.M2 / float64(f.Payments-1))
}

// FeatureStore keeps agent histories.
type FeatureStore interface {
	// Features reads the history for this payment and records the attempt.
	Features(ctx context.Context, agentID, intentID, payee string, now time.Time) (Features, error)
	// Observe adds a settled payment to the history.
	Observe(ctx context.Context, agentID, payee string, amount domain.Money) error
}

// RulesConfig sets the rules' points and limits. Zero values take defaults.
type RulesConfig struct {
	MinHistory  int           // payments needed before amount and payee rules apply (default 5)
	BurstWindow time.Duration // default 10 minutes
}

// Rules is the stage-1 scorer: five explainable rules, summed and capped at 100.
type Rules struct {
	Store  FeatureStore
	Config RulesConfig
}

var ist = time.FixedZone("IST", 5*3600+1800)

// Score implements Scorer.
func (r Rules) Score(ctx context.Context, in Input) (Score, error) {
	cfg := r.Config.withDefaults()
	f, err := r.Store.Features(ctx, in.Agent.ID, in.Payment.ID, in.Payment.PayeeVPA, in.Now)
	if err != nil {
		return Score{}, fmt.Errorf("risk: features: %w", err)
	}
	return score(cfg, f, in), nil
}

// points per signal; the order here is the order signals are reported in.
var points = []struct {
	signal string
	pts    int
}{
	{SignalAmountFarAboveUsual, 35}, {SignalBurst, 30}, {SignalAmountAboveUsual, 20}, {SignalNewPayee, 20},
	{SignalJustUnderApproval, 20}, {SignalBurstMild, 15}, {SignalNearPaymentCap, 15}, {SignalNightTime, 15},
}

func score(cfg RulesConfig, f Features, in Input) Score {
	fired := map[string]bool{}
	amount := float64(in.Payment.Amount)

	// 1. Amount far above this agent's usual (only upward: small is not risky).
	if f.Payments >= cfg.MinHistory {
		std := math.Max(f.Std(), math.Max(0.1*f.Mean, 100)) // floor: identical past amounts mustn't make every change "infinite"
		switch z := (amount - f.Mean) / std; {
		case z >= 3:
			fired[SignalAmountFarAboveUsual] = true
		case z >= 2:
			fired[SignalAmountAboveUsual] = true
		}
	}
	// 2. A payee this agent has never paid, once it has a history to compare with.
	if !f.KnownPayee && f.Payments >= cfg.MinHistory {
		fired[SignalNewPayee] = true
	}
	// 3. Bursts: a looping or hijacked agent fires many payments fast.
	switch {
	case f.Attempts >= 6:
		fired[SignalBurst] = true
	case f.Attempts >= 4:
		fired[SignalBurstMild] = true
	}
	// 4. Night-time in India.
	if h := in.Now.In(ist).Hour(); h < 6 {
		fired[SignalNightTime] = true
	}
	// 5. Amounts placed just under a limit, to slip past it (structuring).
	if t := float64(in.Mandate.ApprovalThreshold); t > 0 && amount <= t && amount >= 0.9*t {
		fired[SignalJustUnderApproval] = true
	} else if c := float64(in.Mandate.PerTxnCap); c > 0 && amount <= c && amount >= 0.95*c {
		fired[SignalNearPaymentCap] = true
	}

	s := Score{ModelVersion: RulesVersion}
	for _, p := range points {
		if fired[p.signal] {
			s.Value += p.pts
			s.Signals = append(s.Signals, p.signal)
		}
	}
	s.Value = min(s.Value, 100)
	return s
}

func (c RulesConfig) withDefaults() RulesConfig {
	if c.MinHistory <= 0 {
		c.MinHistory = 5
	}
	if c.BurstWindow <= 0 {
		c.BurstWindow = 10 * time.Minute
	}
	return c
}
