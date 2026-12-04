// Package risk scores how unusual a payment is for the agent making it.
// The pipeline depends only on the Scorer interface. Which scorer runs is
// configuration (see FromConfig): the LightGBM model with the rules for
// reasons, the rules alone, a fixed stub, or none; and a payee-risk scorer
// such as Detektive can run beside any of them (see WithPayee).
package risk

import (
	"context"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
)

// Input is what a scorer may look at.
type Input struct {
	Now     time.Time
	Agent   domain.Agent
	Mandate domain.Mandate
	Payment domain.Intent
}

// Score is 0 (normal) to 100 (almost certainly bad).
type Score struct {
	Value        int
	ModelVersion string
	Signals      []string // what raised the score, most serious first
}

// Scorer rates one payment.
type Scorer interface {
	Score(ctx context.Context, in Input) (Score, error)
}

// None scores every payment 0.
type None struct{}

func (None) Score(context.Context, Input) (Score, error) { return Score{ModelVersion: "none"}, nil }

// Thresholds turn a score into a verdict: under Approve allows, Approve to
// Deny asks a human, over Deny refuses.
type Thresholds struct {
	Approve int // default 40
	Deny    int // default 75
}

// Verdict maps a score to a verdict and, unless it allows, a reason.
func (t Thresholds) Verdict(score int) (domain.Verdict, domain.Reason) {
	if t.Approve == 0 && t.Deny == 0 {
		t = Thresholds{Approve: 40, Deny: 75}
	}
	switch {
	case score > t.Deny:
		return domain.VerdictDeny, domain.ReasonRiskHigh
	case score >= t.Approve:
		return domain.VerdictRequireApproval, domain.ReasonRiskElevated
	}
	return domain.VerdictAllow, ""
}
