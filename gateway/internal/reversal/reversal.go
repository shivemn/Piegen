package reversal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/shivemn/piegen/gateway/internal/budget"
	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/intents"
	"github.com/shivemn/piegen/gateway/internal/payments"
	"github.com/shivemn/piegen/gateway/internal/rail"
)

var (
	// ErrNotFound means no payment of this user's with that id.
	ErrNotFound = errors.New("reversal: no such payment")
	// ErrNotSettled means the payment hasn't settled (or never will), so
	// there is nothing to give back yet.
	ErrNotSettled = errors.New("reversal: payment is not settled")
	// ErrReversed means the payment was already undone.
	ErrReversed = errors.New("reversal: payment already reversed")
	// ErrIrreversible means the payment's action has no inverse.
	ErrIrreversible = errors.New("reversal: payment cannot be reversed")
	// ErrWindowPassed means the payment is past its undo window.
	ErrWindowPassed = errors.New("reversal: undo window has passed")
)

// Via says who asked for a reversal.
type Via string

const (
	ViaUser    Via = "user"    // the user pressed Undo
	ViaContain Via = "contain" // the kill switch
)

// Job is a payment with its reversal plan and how its runs went.
type Job struct {
	Intent        intents.Record
	Plan          domain.ReversalPlan
	Attempts      int
	Via           Via
	RefundRef     string // the client_ref of the current attempt
	RefundID      string // the rail's refund id, once it answered
	LastError     string
	NextAttemptAt time.Time
	UpdatedAt     time.Time
}

// Settled reports whether the job is finished either way: done, or failed
// for good (a human has to look).
func (j Job) Settled() bool {
	return j.Plan.Status == domain.ReversalDone || j.Plan.Status == domain.ReversalFailed
}

// Store keeps plans in Postgres. Every change is guarded by the plan's
// current state, so the API, the webhook and the reconciler can race.
type Store interface {
	// Claim starts an attempt: the payment must be settled, its plan
	// runnable at now, and (unless userID is "") the payment the user's.
	// It sets the plan executing with a new refund_ref. A plan already
	// executing is returned with started false.
	Claim(ctx context.Context, userID, intentID string, via Via, now time.Time) (job Job, started bool, err error)
	Get(ctx context.Context, intentID string) (Job, error)
	// ByTxn finds the job for a payment's rail transaction.
	ByTxn(ctx context.Context, railTxnID string) (Job, error)
	// SetRefundID records the rail's refund for the attempt ref.
	SetRefundID(ctx context.Context, intentID, ref, refundID string, at time.Time) error
	// Done marks the payment reversed and the plan done, with a ledger row
	// and an event, in one transaction. moved is false if it already was.
	Done(ctx context.Context, intentID, refundID string, payload []byte, at time.Time) (rec intents.Record, moved bool, err error)
	// Failed ends attempt ref: back to planned to retry at retryAt, or
	// failed for good when retryAt is zero (with an event for a human).
	// moved is false if ref is no longer the current attempt.
	Failed(ctx context.Context, intentID, ref, reason string, retryAt, at time.Time) (moved bool, err error)
	// Due lists work the request path left: attempts with no answer since
	// before cutoff, retries due at now, and settled, still-reversible
	// payments of revoked agents that no reversal has started for.
	Due(ctx context.Context, now, cutoff time.Time, limit int) ([]Job, error)
}

// Budget gives a refunded payment's money back to its mandate.
type Budget interface {
	Unspend(ctx context.Context, mandateID, intentID string) (budget.Outcome, domain.Money, error)
}

// Alerts tells the user when a reversal needs them.
type Alerts interface {
	ReversalFailed(ctx context.Context, rec intents.Record, reason string) error
}

// Service runs reversal plans.
type Service struct {
	Store    Store
	Rail     rail.Refunder
	RailName string // for ledger rows (default "railsim")
	Budget   Budget
	Alerts   Alerts // optional

	// For the kill switch (Contain).
	Agents AgentStore
	Holds  Holds

	MaxAttempts int           // refunds asked for before a human is needed (default 3)
	Backoff     time.Duration // first retry delay, doubled each time (default 1 minute)
	Wait        time.Duration // how long Undo waits for the refund to land (default 5 s)
	Grace       time.Duration // an attempt with no answer this long is checked again (default 30 s)
	Poll        time.Duration // how often waiting checks (default 50 ms)

	Now func() time.Time
	Log *slog.Logger
}

// Undo reverses one of the user's payments and waits up to Wait for the
// refund to land. The job it returns is done, or still executing (the
// webhook or the reconciler finishes it), or planned for a retry.
func (s *Service) Undo(ctx context.Context, userID, intentID string) (Job, error) {
	job, err := s.start(ctx, userID, intentID, ViaUser)
	if err != nil {
		return job, err
	}
	return s.wait(ctx, job, s.wait0())
}

// start claims and runs one attempt.
func (s *Service) start(ctx context.Context, userID, intentID string, via Via) (Job, error) {
	job, started, err := s.Store.Claim(ctx, userID, intentID, via, s.now())
	if err != nil || !started {
		return job, err
	}
	return s.execute(ctx, job)
}

// execute asks the rail for the attempt's refund. Asking again with the
// same refund_ref is harmless: the rail returns the same refund.
func (s *Service) execute(ctx context.Context, job Job) (Job, error) {
	inv := "upi.refund"
	var st Steps
	if json.Unmarshal(job.Plan.Steps, &st) == nil && st.Inverse != "" {
		inv = st.Inverse
	}
	if inv != "upi.refund" || job.Plan.Kind != domain.ReversalRefund {
		return s.fail(ctx, job, "no way to run "+inv, true)
	}
	rf, err := s.Rail.Refund(ctx, rail.RefundRequest{
		ClientRef: job.RefundRef, TxnID: job.Intent.RailTxnID, Amount: job.Intent.Amount,
		Reason: "undo " + job.Intent.ID,
	})
	if rj, ok := rail.AsRejected(err); ok {
		return s.fail(ctx, job, rj.Code+": "+rj.Message, true)
	}
	if err != nil {
		// No answer: the attempt stays executing, and the reconciler asks
		// again with the same refund_ref after Grace.
		s.log().Warn("refund request failed; will retry", "intent", job.Intent.ID, "err", err)
		return job, nil
	}
	if err := s.Store.SetRefundID(ctx, job.Intent.ID, job.RefundRef, rf.ID, s.now()); err != nil {
		return job, err
	}
	job.RefundID = rf.ID
	if rf.Status != rail.Pending {
		if err := s.ApplyRefund(ctx, rf); err != nil {
			return job, err
		}
		return s.Store.Get(ctx, job.Intent.ID)
	}
	return job, nil
}

// ApplyRefund takes a refund the rail reported (webhook or status check)
// and finishes its reversal. Repeats are harmless.
func (s *Service) ApplyRefund(ctx context.Context, rf rail.Refund) error {
	if strings.HasPrefix(rf.ClientRef, payments.DrillPrefix) {
		return nil // the drill checks its own refunds
	}
	if rf.Status == rail.Pending {
		return nil
	}
	job, err := s.Store.ByTxn(ctx, rf.TxnID)
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("%w: no payment with rail transaction %q", rail.ErrBadEvent, rf.TxnID)
	}
	if err != nil {
		return err
	}
	if rf.Amount != job.Intent.Amount {
		return fmt.Errorf("%w: refund of %s for a payment of %s", rail.ErrBadEvent, rf.Amount, job.Intent.Amount)
	}

	if rf.Status == rail.Failed {
		if rf.ClientRef != job.RefundRef || job.Plan.Status != domain.ReversalExecuting {
			return nil // an earlier attempt, or already handled
		}
		code := rf.FailureCode
		if code == "" {
			code = "REFUND_FAILED"
		}
		_, err := s.fail(ctx, job, "refund failed: "+code, false)
		return err
	}

	payload, _ := json.Marshal(struct {
		IntentID      string `json:"intent_id"`
		Event         string `json:"event"`
		Rail          string `json:"rail"`
		RefundID      string `json:"refund_id"`
		RailTxnID     string `json:"rail_txn_id"`
		AmountPaise   int64  `json:"amount_paise"`
		BankReference string `json:"bank_reference,omitempty"`
		RequestedVia  string `json:"requested_via"`
	}{job.Intent.ID, string(domain.EventReversed), s.railName(rf), rf.ID, rf.TxnID, int64(rf.Amount), rf.BankReference, string(job.Via)})
	rec, moved, err := s.Store.Done(ctx, job.Intent.ID, rf.ID, payload, s.now())
	if err != nil {
		return err
	}
	if !moved {
		return nil
	}
	// After the commit: if Redis fails, the reconciler's budget rebuild
	// leaves reversed payments out anyway.
	if _, _, err := s.Budget.Unspend(ctx, rec.MandateID, rec.ID); err != nil {
		s.log().Warn("budget not given back after a refund; the reconciler will repair it", "intent", rec.ID, "err", err)
	}
	return nil
}

// fail ends an attempt: retried after a backoff, or, when permanent or out
// of attempts, failed for good and flagged to the user.
func (s *Service) fail(ctx context.Context, job Job, reason string, permanent bool) (Job, error) {
	final := permanent || job.Attempts >= s.maxAttempts()
	var retryAt time.Time
	if !final {
		retryAt = s.now().Add(s.backoff() << (job.Attempts - 1))
	}
	moved, err := s.Store.Failed(ctx, job.Intent.ID, job.RefundRef, reason, retryAt, s.now())
	if err != nil {
		return job, err
	}
	if moved && final {
		s.log().Error("reversal failed; a person needs to look", "intent", job.Intent.ID, "attempts", job.Attempts, "reason", reason)
		if s.Alerts != nil {
			if err := s.Alerts.ReversalFailed(ctx, job.Intent, reason); err != nil {
				s.log().Warn("reversal failure alert not sent", "intent", job.Intent.ID, "err", err)
			}
		}
	}
	return s.Store.Get(ctx, job.Intent.ID)
}

// RetryDue finishes what the request path left: it re-asks the rail about
// attempts that got no answer, runs retries that are due, and starts
// reversals for revoked agents' payments that settled after the kill
// switch. It returns how many jobs it touched.
func (s *Service) RetryDue(ctx context.Context, limit int) (int, error) {
	now := s.now()
	jobs, err := s.Store.Due(ctx, now, now.Add(-s.grace()), limit)
	if err != nil {
		return 0, err
	}
	var errs []error
	for _, job := range jobs {
		var err error
		switch {
		case job.Plan.Status == domain.ReversalExecuting && job.RefundID != "":
			var rf rail.Refund
			if rf, err = s.Rail.RefundStatus(ctx, job.RefundID); err == nil {
				err = s.ApplyRefund(ctx, rf)
			}
		case job.Plan.Status == domain.ReversalExecuting:
			_, err = s.execute(ctx, job)
		default: // a retry that is due, or a revoked agent's payment
			via := job.Via
			if via == "" {
				via = ViaContain
			}
			_, err = s.start(ctx, "", job.Intent.ID, via)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", job.Intent.ID, err))
		}
	}
	return len(jobs), errors.Join(errs...)
}

// wait polls until the job is finished, waiting on a retry, or d passes.
func (s *Service) wait(ctx context.Context, job Job, d time.Duration) (Job, error) {
	deadline := time.Now().Add(d)
	for job.Plan.Status == domain.ReversalExecuting && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return job, nil
		case <-time.After(s.poll()):
		}
		next, err := s.Store.Get(ctx, job.Intent.ID)
		if err != nil {
			return job, err
		}
		job = next
	}
	return job, nil
}

func (s *Service) railName(rf rail.Refund) string {
	if rf.Rail != "" {
		return rf.Rail
	}
	if s.RailName != "" {
		return s.RailName
	}
	return "railsim"
}

func (s *Service) maxAttempts() int { return pos(s.MaxAttempts, 3) }
func (s *Service) backoff() time.Duration {
	return posD(s.Backoff, time.Minute)
}
func (s *Service) wait0() time.Duration { return posD(s.Wait, 5*time.Second) }
func (s *Service) grace() time.Duration { return posD(s.Grace, 30*time.Second) }
func (s *Service) poll() time.Duration  { return posD(s.Poll, 50*time.Millisecond) }

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func pos(v, def int) int {
	if v > 0 {
		return v
	}
	return def
}

func posD(v, def time.Duration) time.Duration {
	if v > 0 {
		return v
	}
	return def
}
