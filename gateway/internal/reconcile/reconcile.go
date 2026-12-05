// Package reconcile finishes what the request path left open. Every minute
// it:
//
//  1. decides payments stuck in "received" (the pipeline failed closed),
//  2. sends payments stuck in "authorised" (a crash before submit),
//  3. asks the rail about payments stuck in "submitted" (a lost webhook),
//     and marks ones the rail can't answer for as "pending_check",
//  4. expires approvals nobody answered by their expiry and frees their holds,
//  5. compares each live mandate's Redis budget with Postgres and rebuilds
//     it from Postgres, the source of truth, if they disagree.
//
// Every step is idempotent, so two gateways reconciling at once is safe.
package reconcile

import (
	"context"
	"log/slog"
	"time"

	"github.com/shivemn/piegen/gateway/internal/budget"
	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/intents"
	"github.com/shivemn/piegen/gateway/internal/pipeline"
)

// MoneyRow is one payment that counts toward a mandate's budget.
type MoneyRow struct {
	IntentID  string
	Amount    domain.Money
	State     domain.State
	UpdatedAt time.Time
}

// Store finds open work in Postgres.
type Store interface {
	// Stale lists payments in state last changed before the cutoff, oldest first.
	Stale(ctx context.Context, state domain.State, before time.Time, limit int) ([]intents.Record, error)
	MarkPendingCheck(ctx context.Context, id string, at time.Time) (bool, error)
	// DueApprovals lists payments whose approval is still pending at its expiry.
	DueApprovals(ctx context.Context, now time.Time, limit int) ([]intents.Record, error)
	// ExpireApproval marks the approval and the payment expired.
	ExpireApproval(ctx context.Context, id string, at time.Time) (bool, error)
	// LiveMandates lists mandates that may still hold or move money.
	LiveMandates(ctx context.Context, now time.Time) ([]string, error)
	// MandateMoney lists the payments that count toward a mandate's budget.
	MandateMoney(ctx context.Context, mandateID string) ([]MoneyRow, error)
}

// Decider is the decision pipeline.
type Decider interface {
	Decide(ctx context.Context, rec intents.Record) (pipeline.Result, error)
}

// Payments sends payments and asks the rail about them.
type Payments interface {
	Submit(ctx context.Context, rec intents.Record) (intents.Record, error)
	Refresh(ctx context.Context, rec intents.Record) (intents.Record, error)
}

// Budget is the Redis side.
type Budget interface {
	State(ctx context.Context, mandateID string) (spent, held domain.Money, err error)
	Release(ctx context.Context, mandateID, intentID string) (budget.Outcome, domain.Money, error)
	Rebuild(ctx context.Context, mandateID string, s budget.Snapshot) (spent, held domain.Money, err error)
}

// Reconciler holds the jobs' dependencies and timings.
type Reconciler struct {
	Store    Store
	Decider  Decider
	Payments Payments // nil when no rail is configured
	Budget   Budget
	// Notifier, if set, tells the user what a decision this run made needs
	// from them (an approval request, or a suspension alert).
	Notifier interface {
		AfterDecision(ctx context.Context, rec intents.Record, d domain.Decision) error
	}
	// Reversals, if set, finishes undo work: refunds with no answer,
	// retries that are due, and revoked agents' late settlements.
	Reversals interface {
		RetryDue(ctx context.Context, limit int) (int, error)
	}

	Grace             time.Duration // leave fresh work to the request path (default 30 s)
	PendingCheckAfter time.Duration // submitted this long without an answer -> pending_check (default 2 min)
	HoldTTL           time.Duration // approval expiry, same as the budget hold (default 15 min)
	Batch             int           // per step per run (default 100)

	Now func() time.Time
	Log *slog.Logger
}

// Report counts what one run did.
type Report struct {
	Decided, Submitted, Refreshed, PendingCheck, Expired int
	Reversals                                            int
	BudgetsChecked, BudgetsRebuilt                       int
	Errors                                               int
}

// Run reconciles every interval until ctx ends.
func (r *Reconciler) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		rep := r.RunOnce(ctx)
		if rep != (Report{BudgetsChecked: rep.BudgetsChecked}) {
			r.log().Info("reconciled", "report", rep)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RunOnce does one pass of every job. Errors are logged and counted; one
// payment's failure never stops the others.
func (r *Reconciler) RunOnce(ctx context.Context) Report {
	var rep Report
	now := r.now()
	cutoff := now.Add(-r.grace())
	fail := func(what, id string, err error) {
		rep.Errors++
		r.log().Warn("reconcile: "+what, "intent", id, "err", err)
	}

	// 1. Undecided payments.
	for _, rec := range r.stale(ctx, domain.StateReceived, cutoff, &rep) {
		res, err := r.Decider.Decide(ctx, rec)
		if err != nil {
			fail("decide", rec.ID, err)
			continue
		}
		rep.Decided++
		if r.Notifier != nil && res.Fresh {
			if err := r.Notifier.AfterDecision(ctx, res.Record, res.Decision); err != nil {
				fail("notify", rec.ID, err)
			}
		}
		if r.Payments != nil && res.Record.State == domain.StateAuthorised {
			if _, err := r.Payments.Submit(ctx, res.Record); err != nil {
				fail("submit", rec.ID, err)
			} else {
				rep.Submitted++
			}
		}
	}

	if r.Payments != nil {
		// 2. Authorised but never sent.
		for _, rec := range r.stale(ctx, domain.StateAuthorised, cutoff, &rep) {
			if _, err := r.Payments.Submit(ctx, rec); err != nil {
				fail("submit", rec.ID, err)
				continue
			}
			rep.Submitted++
		}

		// 3. Sent, no answer yet.
		for _, st := range []domain.State{domain.StateSubmitted, domain.StatePendingCheck} {
			for _, rec := range r.stale(ctx, st, cutoff, &rep) {
				cur, err := r.Payments.Refresh(ctx, rec)
				if err != nil {
					fail("refresh", rec.ID, err)
				} else {
					rep.Refreshed++
				}
				if cur.State == domain.StateSubmitted && rec.UpdatedAt.Before(now.Add(-r.pendingCheckAfter())) {
					if ok, err := r.Store.MarkPendingCheck(ctx, rec.ID, now); err != nil {
						fail("pending_check", rec.ID, err)
					} else if ok {
						rep.PendingCheck++
					}
				}
			}
		}
	}

	// 4. Approvals nobody answered.
	due, err := r.Store.DueApprovals(ctx, now, r.batch())
	if err != nil {
		fail("list approvals", "", err)
	}
	for _, rec := range due {
		ok, err := r.Store.ExpireApproval(ctx, rec.ID, now)
		if err != nil {
			fail("expire", rec.ID, err)
			continue
		}
		if ok {
			rep.Expired++
			if _, _, err := r.Budget.Release(ctx, rec.MandateID, rec.ID); err != nil {
				fail("release", rec.ID, err) // the hold expires by itself anyway
			}
		}
	}

	// 5. Reversals.
	if r.Reversals != nil {
		n, err := r.Reversals.RetryDue(ctx, r.batch())
		rep.Reversals = n
		if err != nil {
			fail("reversals", "", err)
		}
	}

	// 6. Budgets.
	ids, err := r.Store.LiveMandates(ctx, now)
	if err != nil {
		fail("list mandates", "", err)
	}
	for _, id := range ids {
		rebuilt, err := r.CheckBudget(ctx, id)
		rep.BudgetsChecked++
		if err != nil {
			fail("budget "+id, "", err)
		} else if rebuilt {
			rep.BudgetsRebuilt++
		}
	}
	return rep
}

// CheckBudget compares one mandate's Redis budget with Postgres and
// rebuilds it if they disagree. Redis may hold more than Postgres shows,
// but only for payments still being decided.
func (r *Reconciler) CheckBudget(ctx context.Context, mandateID string) (bool, error) {
	taken := r.now()
	rows, err := r.Store.MandateMoney(ctx, mandateID)
	if err != nil {
		return false, err
	}
	snap := budget.Snapshot{Taken: taken, Settled: map[string]domain.Money{}}
	var inflight domain.Money
	for _, row := range rows {
		switch row.State {
		case domain.StateSettled:
			snap.Settled[row.IntentID] = row.Amount
		case domain.StatePendingApproval:
			snap.Holds = append(snap.Holds, budget.SnapshotHold{IntentID: row.IntentID, Amount: row.Amount, Expires: row.UpdatedAt.Add(r.holdTTL())})
		case domain.StateAuthorised, domain.StateSubmitted, domain.StatePendingCheck:
			// Money in flight stays held until the rail answers.
			snap.Holds = append(snap.Holds, budget.SnapshotHold{IntentID: row.IntentID, Amount: row.Amount, Expires: taken.Add(r.holdTTL())})
		case domain.StateReceived:
			snap.InFlight = append(snap.InFlight, row.IntentID)
			inflight += row.Amount
		}
	}

	spent, held, err := r.Budget.State(ctx, mandateID)
	if err != nil {
		return false, err
	}
	want := snap.Held(taken)
	if spent == snap.Spent() && held >= want && held <= want+inflight {
		return false, nil
	}
	gotSpent, gotHeld, err := r.Budget.Rebuild(ctx, mandateID, snap)
	if err != nil {
		return false, err
	}
	r.log().Warn("budget rebuilt from Postgres", "mandate", mandateID,
		"redis_spent", spent, "redis_held", held, "spent", gotSpent, "held", gotHeld)
	return true, nil
}

func (r *Reconciler) stale(ctx context.Context, s domain.State, before time.Time, rep *Report) []intents.Record {
	recs, err := r.Store.Stale(ctx, s, before, r.batch())
	if err != nil {
		rep.Errors++
		r.log().Warn("reconcile: list", "state", s, "err", err)
	}
	return recs
}

func (r *Reconciler) grace() time.Duration { return or(r.Grace, 30*time.Second) }
func (r *Reconciler) pendingCheckAfter() time.Duration {
	return or(r.PendingCheckAfter, 2*time.Minute)
}
func (r *Reconciler) holdTTL() time.Duration { return or(r.HoldTTL, 15*time.Minute) }
func (r *Reconciler) batch() int {
	if r.Batch > 0 {
		return r.Batch
	}
	return 100
}

func or(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

func (r *Reconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Reconciler) log() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return slog.Default()
}
