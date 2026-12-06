package domain

import (
	"errors"
	"fmt"
	"time"
)

// Verdict is the gateway's answer to a payment.
type Verdict string

const (
	VerdictAllow           Verdict = "allow"
	VerdictRequireApproval Verdict = "require_approval"
	VerdictDeny            Verdict = "deny"
)

// strictness orders verdicts: when checks disagree, the strictest wins.
var strictness = map[Verdict]int{VerdictAllow: 0, VerdictRequireApproval: 1, VerdictDeny: 2}

// Strictest returns the most restrictive verdict; with none it returns deny,
// so a pipeline that forgot to vote can never allow a payment.
func Strictest(vs ...Verdict) Verdict {
	if len(vs) == 0 {
		return VerdictDeny
	}
	out := VerdictAllow
	for _, v := range vs {
		s, ok := strictness[v]
		if !ok {
			return VerdictDeny
		}
		if s > strictness[out] {
			out = v
		}
	}
	return out
}

// Reason is a stable, machine-readable code explaining a verdict.
// Agents receive it, so it must never change meaning once released.
type Reason string

const (
	ReasonAgentNotActive     Reason = "agent_not_active"
	ReasonBadSignature       Reason = "bad_signature"
	ReasonReplay             Reason = "replayed_request"
	ReasonMandateNotUsable   Reason = "mandate_not_usable"
	ReasonPayeeNotInMandate  Reason = "payee_not_in_mandate"
	ReasonOverPerTxnCap      Reason = "over_per_payment_cap"
	ReasonOverBudget         Reason = "over_budget"
	ReasonRateLimited        Reason = "rate_limited"
	ReasonOverApprovalAmount Reason = "over_approval_threshold"
	ReasonRiskHigh           Reason = "risk_high"
	ReasonRiskElevated       Reason = "risk_elevated"
	ReasonRiskUnavailable    Reason = "risk_unavailable" // the scorer failed; a human decides
	ReasonApprovalFatigue    Reason = "approval_fatigue" // too many approval requests this hour; the agent is suspended
	ReasonIrreversible       Reason = "irreversible_action"
	ReasonCategoryMismatch   Reason = "category_mismatch"    // the agent claimed a category the payee doesn't have
	ReasonSplitOverThreshold Reason = "split_over_threshold" // with this agent's last few minutes of payments, over the approval threshold
	ReasonRepeatPayment      Reason = "repeat_payment"       // the same amount to the same payee again within minutes
)

// Decision records why the gateway decided what it did.
type Decision struct {
	IntentID      string
	Verdict       Verdict
	Reasons       []Reason
	PolicyVersion string
	RiskScore     int // 0-100
	ModelVersion  string
	Latency       time.Duration
	DecidedAt     time.Time
}

var ErrInvalidDecision = errors.New("invalid decision")

// Validate enforces that every non-allow verdict is explained.
func (d Decision) Validate() error {
	if _, ok := strictness[d.Verdict]; !ok {
		return fmt.Errorf("%w: unknown verdict %q", ErrInvalidDecision, d.Verdict)
	}
	if d.Verdict != VerdictAllow && len(d.Reasons) == 0 {
		return fmt.Errorf("%w: %s needs at least one reason", ErrInvalidDecision, d.Verdict)
	}
	if d.RiskScore < 0 || d.RiskScore > 100 {
		return fmt.Errorf("%w: risk score %d outside 0-100", ErrInvalidDecision, d.RiskScore)
	}
	return nil
}

// NextState is where an intent goes after this decision.
func (d Decision) NextState() State {
	switch d.Verdict {
	case VerdictAllow:
		return StateAuthorised
	case VerdictRequireApproval:
		return StatePendingApproval
	default:
		return StateDenied
	}
}
