package reversal

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/payments"
	"github.com/shivemn/piegen/gateway/internal/rail"
)

// DrillResult is one run of one inverse.
type DrillResult struct {
	Inverse   string
	OK        bool
	Detail    string
	RailTxnID string
	RefundID  string
	Started   time.Time
	Finished  time.Time
}

// DrillStore records drills.
type DrillStore interface {
	// Record saves a result and queues a piegen.drill.passed or .failed event.
	Record(ctx context.Context, r DrillResult) error
	// LastRun is when the inverse was last drilled (zero if never).
	LastRun(ctx context.Context, inverse string) (time.Time, error)
}

// DrillRail is a rail that can pay and refund.
type DrillRail interface {
	rail.Rail
	rail.Refunder
}

// Drill proves every inverse in the Registry still works, by making a small
// real payment to a drill payee and running its inverse. A broken refund
// path is found on a quiet day, not when a user needs it.
type Drill struct {
	Rail     DrillRail
	Store    DrillStore
	PayerVPA string
	PayeeVPA string        // default drill@piegen
	Amount   domain.Money  // default ₹1
	Every    time.Duration // default weekly
	Timeout  time.Duration // per step (default 30 s)
	Poll     time.Duration // default 200 ms
	Now      func() time.Time
	Log      *slog.Logger
}

// Run checks every check whether a drill is due, until ctx ends. The last
// run is read from the store, so a restart doesn't reset the week.
func (d *Drill) Run(ctx context.Context, check time.Duration) {
	t := time.NewTicker(check)
	defer t.Stop()
	for {
		for _, inv := range Registry {
			last, err := d.Store.LastRun(ctx, inv.Inverse)
			if err != nil {
				d.log().Warn("drill: last run unknown", "inverse", inv.Inverse, "err", err)
				continue
			}
			if d.now().Sub(last) >= d.every() {
				d.runOne(ctx, inv)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RunOnce drills every inverse now.
func (d *Drill) RunOnce(ctx context.Context) []DrillResult {
	var out []DrillResult
	for _, inv := range Registry {
		out = append(out, d.runOne(ctx, inv))
	}
	return out
}

func (d *Drill) runOne(ctx context.Context, inv Inverse) DrillResult {
	r := DrillResult{Inverse: inv.Inverse, Started: d.now()}
	err := d.drill(ctx, inv, &r)
	r.Finished, r.OK = d.now(), err == nil
	if err != nil {
		r.Detail = err.Error()
		d.log().Error("refund drill failed", "inverse", inv.Inverse, "err", err)
	} else {
		d.log().Info("refund drill passed", "inverse", inv.Inverse, "took", r.Finished.Sub(r.Started))
	}
	if err := d.Store.Record(ctx, r); err != nil {
		d.log().Warn("drill result not saved", "inverse", inv.Inverse, "err", err)
	}
	return r
}

func (d *Drill) drill(ctx context.Context, inv Inverse, r *DrillResult) error {
	if inv.Kind != domain.ReversalRefund {
		return fmt.Errorf("no drill for %s", inv.Inverse)
	}
	var b [6]byte
	_, _ = rand.Read(b[:])
	ref := payments.DrillPrefix + d.now().UTC().Format("20060102") + "_" + hex.EncodeToString(b[:])
	amount := d.amount()

	tx, err := d.Rail.Submit(ctx, rail.Payment{ClientRef: ref, PayerVPA: d.PayerVPA, PayeeVPA: d.payee(), Amount: amount,
		Note: "Piegen refund drill"})
	if err != nil {
		return fmt.Errorf("drill payment: %w", err)
	}
	r.RailTxnID = tx.ID
	if tx, err = until(ctx, d, func() (rail.Txn, rail.Status, error) {
		t, err := d.Rail.Status(ctx, tx.ID)
		return t, t.Status, err
	}); err != nil {
		return fmt.Errorf("drill payment %s: %w", r.RailTxnID, err)
	}
	if tx.Status != rail.Settled {
		return fmt.Errorf("drill payment %s did not settle: %s", tx.ID, tx.FailureCode)
	}

	rf, err := d.Rail.Refund(ctx, rail.RefundRequest{ClientRef: ref, TxnID: tx.ID, Amount: amount, Reason: "refund drill"})
	if err != nil {
		return fmt.Errorf("drill refund: %w", err)
	}
	r.RefundID = rf.ID
	if rf, err = until(ctx, d, func() (rail.Refund, rail.Status, error) {
		x, err := d.Rail.RefundStatus(ctx, rf.ID)
		return x, x.Status, err
	}); err != nil {
		return fmt.Errorf("drill refund %s: %w", r.RefundID, err)
	}
	if rf.Status != rail.Settled {
		code := rf.FailureCode
		if code == "" {
			code = "unknown reason"
		}
		return fmt.Errorf("drill refund %s failed: %s", rf.ID, code)
	}
	if rf.Amount != amount {
		return fmt.Errorf("drill refund %s gave back %s of %s", rf.ID, rf.Amount, amount)
	}
	return nil
}

var errDrillTimeout = errors.New("no answer within the drill's timeout")

// until polls get until the status leaves pending or the timeout passes.
func until[T any](ctx context.Context, d *Drill, get func() (T, rail.Status, error)) (T, error) {
	deadline := time.Now().Add(posD(d.Timeout, 30*time.Second))
	for {
		v, st, err := get()
		if err == nil && st != rail.Pending {
			return v, nil
		}
		if time.Now().After(deadline) {
			if err != nil {
				return v, err
			}
			return v, errDrillTimeout
		}
		select {
		case <-ctx.Done():
			return v, ctx.Err()
		case <-time.After(posD(d.Poll, 200*time.Millisecond)):
		}
	}
}

func (d *Drill) payee() string {
	if d.PayeeVPA != "" {
		return d.PayeeVPA
	}
	return "drill@piegen"
}

func (d *Drill) amount() domain.Money {
	if d.Amount > 0 {
		return d.Amount
	}
	return domain.Rupees(1)
}

func (d *Drill) every() time.Duration { return posD(d.Every, 7*24*time.Hour) }

func (d *Drill) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

func (d *Drill) log() *slog.Logger {
	if d.Log != nil {
		return d.Log
	}
	return slog.Default()
}
