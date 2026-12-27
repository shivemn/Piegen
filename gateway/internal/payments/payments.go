// Package payments moves authorised payments through a rail: submit, then
// settle or fail when the rail reports back (webhook or status check).
//
// The payment is marked "submitted" before the rail is called, so a webhook
// can never arrive for a payment the gateway still thinks is unsent. If the
// call fails or the gateway crashes mid-call, the payment stays "submitted"
// and the reconciler asks again; the rail's client_ref (the intent id)
// guarantees a second submit returns the first transaction.
package payments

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
	"github.com/shivemn/piegen/gateway/internal/rail"
)

// Store persists payment state changes.
type Store interface {
	Get(ctx context.Context, id string) (intents.Record, error)
	// MarkSubmitted moves authorised -> submitted. moved is false if the
	// payment was not authorised; rec is then its current state.
	MarkSubmitted(ctx context.Context, id string, at time.Time) (rec intents.Record, moved bool, err error)
	// SetRailTxn records the rail's transaction id once.
	SetRailTxn(ctx context.Context, id, railTxnID string) error
	// Finish moves submitted or pending_check -> to (settled or failed), with a
	// ledger row and an event, in one transaction.
	Finish(ctx context.Context, id string, to domain.State, railTxnID string, payload []byte, at time.Time) (rec intents.Record, moved bool, err error)
}

// Budget turns holds into spending, or frees them.
type Budget interface {
	Settle(ctx context.Context, mandateID, intentID string, amount domain.Money) (budget.Outcome, domain.Money, error)
	Release(ctx context.Context, mandateID, intentID string) (budget.Outcome, domain.Money, error)
}

// DrillPrefix starts the client reference of every payment the refund
// drill makes. Such payments have no intent; their webhooks are ignored.
const DrillPrefix = "drill_"

// Service runs payments through one rail.
type Service struct {
	Rail     rail.Rail
	Store    Store
	Budget   Budget
	PayerVPA string // the account money leaves from
	// History, if set, learns from each settled payment (the risk rules'
	// per-agent amounts and payees).
	History interface {
		Observe(ctx context.Context, agentID, payee string, amount domain.Money) error
	}
	Now func() time.Time
	Log *slog.Logger
}

// Submit sends an authorised (or already submitted) payment to the rail and
// returns its latest state. Other states are returned unchanged. On a
// transient rail error the payment stays "submitted" and err is set.
func (s *Service) Submit(ctx context.Context, rec intents.Record) (intents.Record, error) {
	if rec.State == domain.StateAuthorised {
		cur, _, err := s.Store.MarkSubmitted(ctx, rec.ID, s.now())
		if err != nil {
			return rec, err
		}
		rec = cur
	}
	if rec.State != domain.StateSubmitted && rec.State != domain.StatePendingCheck {
		return rec, nil
	}

	tx, err := s.Rail.Submit(ctx, rail.Payment{
		ClientRef: rec.ID, PayerVPA: s.PayerVPA, PayeeVPA: rec.PayeeVPA, Amount: rec.Amount, Note: rec.Purpose,
	})
	if rej, ok := rail.AsRejected(err); ok {
		s.log().Info("rail rejected payment", "intent", rec.ID, "code", rej.Code, "message", rej.Message)
		return s.finish(ctx, rec, rail.Txn{ClientRef: rec.ID, PayeeVPA: rec.PayeeVPA, Amount: rec.Amount,
			Status: rail.Failed, FailureCode: rej.Code})
	}
	if err != nil {
		return rec, fmt.Errorf("payments: submit %s: %w", rec.ID, err)
	}
	if err := s.checkMatches(rec, tx); err != nil {
		return rec, err
	}
	if rec.RailTxnID == "" {
		if err := s.Store.SetRailTxn(ctx, rec.ID, tx.ID); err != nil {
			return rec, err
		}
		rec.RailTxnID = tx.ID
	}
	if tx.Status == rail.Pending {
		return rec, nil
	}
	return s.finish(ctx, rec, tx)
}

// Apply takes a transaction the rail reported (webhook or status check) and
// settles or fails its payment. Repeats are harmless.
func (s *Service) Apply(ctx context.Context, tx rail.Txn) error {
	if strings.HasPrefix(tx.ClientRef, DrillPrefix) {
		return nil // the refund drill's own payment, not a user's
	}
	rec, err := s.Store.Get(ctx, tx.ClientRef)
	if errors.Is(err, intents.ErrNotFound) {
		return fmt.Errorf("%w: no payment %q", rail.ErrBadEvent, tx.ClientRef)
	}
	if err != nil {
		return err
	}
	if err := s.checkMatches(rec, tx); err != nil {
		return err
	}
	if tx.Status == rail.Pending {
		return nil
	}
	_, err = s.finish(ctx, rec, tx)
	return err
}

// Refresh asks the rail where a submitted payment stands and applies it.
func (s *Service) Refresh(ctx context.Context, rec intents.Record) (intents.Record, error) {
	if rec.RailTxnID == "" { // the first submit never got an answer
		return s.Submit(ctx, rec)
	}
	tx, err := s.Rail.Status(ctx, rec.RailTxnID)
	if err != nil {
		return rec, fmt.Errorf("payments: status %s: %w", rec.ID, err)
	}
	if err := s.checkMatches(rec, tx); err != nil {
		return rec, err
	}
	if tx.Status == rail.Pending {
		return rec, nil
	}
	return s.finish(ctx, rec, tx)
}

func (s *Service) finish(ctx context.Context, rec intents.Record, tx rail.Txn) (intents.Record, error) {
	to, ev := domain.StateSettled, domain.EventSettled
	if tx.Status == rail.Failed {
		to, ev = domain.StateFailed, domain.EventFailed
	}
	payload, _ := json.Marshal(struct {
		IntentID      string `json:"intent_id"`
		Event         string `json:"event"`
		Rail          string `json:"rail"`
		RailTxnID     string `json:"rail_txn_id"`
		AmountPaise   int64  `json:"amount_paise"`
		PayeeVPA      string `json:"payee_vpa"`
		BankReference string `json:"bank_reference,omitempty"`
		FailureCode   string `json:"failure_code,omitempty"`
	}{rec.ID, string(ev), railName(s.Rail, tx), tx.ID, int64(rec.Amount), rec.PayeeVPA, tx.BankReference, tx.FailureCode})

	cur, moved, err := s.Store.Finish(ctx, rec.ID, to, tx.ID, payload, s.now())
	if err != nil {
		return rec, err
	}
	if !moved && cur.State != to {
		if cur.State == domain.StateAuthorised || cur.State == domain.StateReceived {
			return cur, fmt.Errorf("%w: payment %s is %s", rail.ErrRetryLater, rec.ID, cur.State)
		}
		if cur.State == domain.StateReversed && to == domain.StateSettled {
			return cur, nil // a late copy of the settlement; the payment was since undone
		}
		// Settled then reported failed (or the reverse): the first answer
		// stands; the rail contradicting itself needs a human.
		s.log().Error("rail contradicts a finished payment", "intent", rec.ID, "state", cur.State, "rail", tx.Status)
		return cur, nil
	}

	// After the database commit: if Redis fails here, the reconciler
	// rebuilds the budget from Postgres. Both calls are idempotent, so a
	// duplicate webhook re-running them is harmless.
	if to == domain.StateSettled {
		_, _, err = s.Budget.Settle(ctx, rec.MandateID, rec.ID, rec.Amount)
		if moved && s.History != nil { // once per payment, not per duplicate webhook
			if herr := s.History.Observe(ctx, rec.AgentID, rec.PayeeVPA, rec.Amount); herr != nil {
				s.log().Warn("risk history update failed", "intent", rec.ID, "err", herr)
			}
		}
	} else {
		_, _, err = s.Budget.Release(ctx, rec.MandateID, rec.ID)
	}
	if err != nil {
		s.log().Warn("budget update after rail result failed; the reconciler will repair it", "intent", rec.ID, "err", err)
	}
	return cur, nil
}

// checkMatches refuses a transaction that isn't the payment the gateway sent.
func (s *Service) checkMatches(rec intents.Record, tx rail.Txn) error {
	if tx.ClientRef != "" && tx.ClientRef != rec.ID {
		return fmt.Errorf("%w: transaction is for %q, not %s", rail.ErrBadEvent, tx.ClientRef, rec.ID)
	}
	if tx.Amount != 0 && tx.Amount != rec.Amount {
		return fmt.Errorf("%w: rail amount %s, payment %s", rail.ErrBadEvent, tx.Amount, rec.Amount)
	}
	if tx.PayeeVPA != "" && !strings.EqualFold(tx.PayeeVPA, rec.PayeeVPA) {
		return fmt.Errorf("%w: rail payee %s, payment %s", rail.ErrBadEvent, tx.PayeeVPA, rec.PayeeVPA)
	}
	if rec.RailTxnID != "" && tx.ID != "" && tx.ID != rec.RailTxnID {
		return fmt.Errorf("%w: rail transaction %s, payment has %s", rail.ErrBadEvent, tx.ID, rec.RailTxnID)
	}
	return nil
}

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

// railName is the rail that moved tx: the one a Router chose, or the
// service's own rail.
func railName(r rail.Rail, tx rail.Txn) string {
	if tx.Rail != "" {
		return tx.Rail
	}
	return r.Name()
}
