package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/intents"
	"github.com/shivemn/piegen/gateway/internal/outbox"
	"github.com/shivemn/piegen/gateway/internal/pipeline"
	"github.com/shivemn/piegen/gateway/internal/reversal"
)

// Decisions implements pipeline.Recorder on Postgres.
type Decisions struct {
	DB *sql.DB
	// ApprovalTTL is how long a parked payment waits for its user (default
	// 10 minutes). Keep it shorter than the budget hold.
	ApprovalTTL time.Duration
	// StepUpAbove: approving a parked payment above this needs the user's
	// PIN (0: never).
	StepUpAbove domain.Money
	// UndoWindow is how long after the decision a payment can be undone
	// (default 7 days).
	UndoWindow time.Duration
}

var _ pipeline.Recorder = Decisions{}

// Record stores the decision and (unless denied) the payment's reversal
// plan, moves the payment out of "received", appends a ledger row for a
// deny, and queues an event, all in one transaction. The
// state guard in the UPDATE makes it happen once however many callers race.
func (s Decisions) Record(ctx context.Context, rec intents.Record, d domain.Decision) (intents.Record, domain.Decision, bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return intents.Record{}, domain.Decision{}, false, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit

	next := d.NextState()
	after, _, err := scanIntent(tx.QueryRowContext(ctx,
		`UPDATE payment_intents SET state = $2, updated_at = $3 WHERE id = $1 AND state = 'received'
		 RETURNING `+intentColumns, rec.ID, string(next), d.DecidedAt))
	if errors.Is(err, intents.ErrNotFound) { // decided already (or no such payment)
		_ = tx.Rollback()
		stored, err := s.Decision(ctx, rec.ID)
		if err != nil {
			return intents.Record{}, domain.Decision{}, false, err
		}
		cur, err := Intents{DB: s.DB}.Get(ctx, rec.ID)
		return cur, stored, false, err
	}
	if err != nil {
		return intents.Record{}, domain.Decision{}, false, err
	}

	reasons, _ := json.Marshal(reasonStrings(d.Reasons))
	if _, err := tx.ExecContext(ctx, `INSERT INTO decisions (intent_id, verdict, reasons, policy_version, risk_score,
			model_version, latency_us, decided_at)
		VALUES ($1, $2, ARRAY(SELECT jsonb_array_elements_text($3::jsonb)), $4, $5, $6, $7, $8)`,
		d.IntentID, string(d.Verdict), string(reasons), d.PolicyVersion, d.RiskScore, d.ModelVersion,
		d.Latency.Microseconds(), d.DecidedAt); err != nil {
		return intents.Record{}, domain.Decision{}, false, err
	}
	if d.Verdict != domain.VerdictDeny {
		// The reversal plan is written before any money can move.
		p := reversal.PlanFor(reversal.ActionPay, rec, d.DecidedAt, s.UndoWindow)
		until := sql.NullTime{Time: p.ReversibleUntil, Valid: !p.ReversibleUntil.IsZero()}
		if _, err := tx.ExecContext(ctx, `INSERT INTO reversal_plans (intent_id, kind, steps, reversible_until, status, updated_at)
			VALUES ($1, $2, $3, $4, 'planned', $5)`, rec.ID, string(p.Kind), []byte(p.Steps), until, d.DecidedAt); err != nil {
			return intents.Record{}, domain.Decision{}, false, err
		}
	}
	if next == domain.StatePendingApproval {
		ttl := s.ApprovalTTL
		if ttl <= 0 {
			ttl = 10 * time.Minute
		}
		stepUp := s.StepUpAbove > 0 && rec.Amount > s.StepUpAbove
		if _, err := tx.ExecContext(ctx, `INSERT INTO approvals (intent_id, user_id, expires_at, created_at, step_up)
			SELECT $1, user_id, $2, $3, $6 FROM mandates WHERE id = $4 AND version = $5`,
			rec.ID, d.DecidedAt.Add(ttl), d.DecidedAt, rec.MandateID, rec.MandateVersion, stepUp); err != nil {
			return intents.Record{}, domain.Decision{}, false, err
		}
	}
	if slices.Contains(d.Reasons, domain.ReasonApprovalFatigue) {
		// Too many approval requests: suspend the agent with the decision.
		res, err := tx.ExecContext(ctx, `UPDATE agents SET status = 'suspended' WHERE id = $1 AND status = 'active'`, rec.AgentID)
		if err != nil {
			return intents.Record{}, domain.Decision{}, false, err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			if err := outbox.Enqueue(ctx, tx, "piegen.agent.suspended", map[string]any{
				"agent_id": rec.AgentID, "reason": domain.ReasonApprovalFatigue, "intent_id": rec.ID,
			}); err != nil {
				return intents.Record{}, domain.Decision{}, false, err
			}
		}
	}
	if d.Verdict == domain.VerdictDeny {
		if _, err := AppendLedger(ctx, tx, d.IntentID, domain.EventDenied, DecisionPayload(d), d.DecidedAt); err != nil {
			return intents.Record{}, domain.Decision{}, false, err
		}
	}
	if err := outbox.Enqueue(ctx, tx, "piegen.intent.decided", map[string]any{
		"intent_id": d.IntentID, "agent_id": rec.AgentID, "mandate_id": rec.MandateID,
		"verdict": d.Verdict, "reasons": reasonStrings(d.Reasons), "risk_score": d.RiskScore,
		"amount_paise": int64(rec.Amount), "state": next, "payee_vpa": rec.PayeeVPA, "purpose": rec.Purpose,
		"decided_at": d.DecidedAt.UTC().Format(time.RFC3339Nano), "latency_ms": float64(d.Latency.Microseconds()) / 1000,
	}); err != nil {
		return intents.Record{}, domain.Decision{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return intents.Record{}, domain.Decision{}, false, err
	}
	return after, d, true, nil
}

// Decision returns the stored decision, or pipeline.ErrNoDecision.
func (s Decisions) Decision(ctx context.Context, intentID string) (domain.Decision, error) {
	var d domain.Decision
	var verdict, reasons string
	var latency int64
	err := s.DB.QueryRowContext(ctx, `SELECT intent_id, verdict, array_to_json(reasons)::text, policy_version,
			risk_score, model_version, latency_us, decided_at
		FROM decisions WHERE intent_id = $1`, intentID).
		Scan(&d.IntentID, &verdict, &reasons, &d.PolicyVersion, &d.RiskScore, &d.ModelVersion, &latency, &d.DecidedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Decision{}, pipeline.ErrNoDecision
	}
	if err != nil {
		return domain.Decision{}, err
	}
	var rs []string
	if err := json.Unmarshal([]byte(reasons), &rs); err != nil {
		return domain.Decision{}, err
	}
	for _, r := range rs {
		d.Reasons = append(d.Reasons, domain.Reason(r))
	}
	d.Verdict, d.Latency = domain.Verdict(verdict), time.Duration(latency)*time.Microsecond
	return d, nil
}

// DecisionPayload is the canonical JSON a ledger row hashes for a decision.
func DecisionPayload(d domain.Decision) []byte {
	b, _ := json.Marshal(struct {
		IntentID      string   `json:"intent_id"`
		Verdict       string   `json:"verdict"`
		Reasons       []string `json:"reasons"`
		PolicyVersion string   `json:"policy_version"`
		RiskScore     int      `json:"risk_score"`
		ModelVersion  string   `json:"model_version"`
		DecidedAt     string   `json:"decided_at"`
	}{d.IntentID, string(d.Verdict), reasonStrings(d.Reasons), d.PolicyVersion, d.RiskScore, d.ModelVersion,
		d.DecidedAt.UTC().Format(time.RFC3339Nano)})
	return b
}

func reasonStrings(rs []domain.Reason) []string {
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, string(r))
	}
	return out
}
