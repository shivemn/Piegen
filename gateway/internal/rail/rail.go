// Package rail is how the gateway moves money. A Rail submits payments and
// reports their status. The UPI simulator is one; Razorpay's test mode is
// the other. A Router sends each payment to the rail that serves its payee.
package rail

import (
	"context"
	"errors"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
)

// Status is where a payment stands on the rail.
type Status string

const (
	Pending Status = "pending"
	Settled Status = "settled"
	Failed  Status = "failed"
)

// Payment is one payment to submit. ClientRef is the gateway's intent id:
// the rail must return the same transaction for the same ClientRef, so a
// retried submit never pays twice.
type Payment struct {
	ClientRef string
	PayerVPA  string
	PayeeVPA  string
	Amount    domain.Money
	Note      string
}

// Txn is the rail's view of a payment.
type Txn struct {
	ID            string
	ClientRef     string
	PayeeVPA      string
	Amount        domain.Money
	Status        Status
	FailureCode   string
	BankReference string // like a UPI RRN, set on success
	UpdatedAt     time.Time
	Rail          string // which rail, when a Router chose it; empty means the Rail's Name()
}

// Rail submits payments and reads their status.
type Rail interface {
	Name() string
	Submit(ctx context.Context, p Payment) (Txn, error)
	Status(ctx context.Context, txnID string) (Txn, error)
}

// Payee is a merchant as the rail knows it. Its category comes from the
// rail (in UPI, from the merchant's registration), not from the agent.
type Payee struct {
	VPA      string
	Name     string
	Category string
}

// Directory lists the merchants a rail knows.
type Directory interface {
	Payees(ctx context.Context) ([]Payee, error)
}

// RefundRequest asks the rail to give a settled payment's money back.
// ClientRef identifies the attempt: the same (TxnID, ClientRef) always
// returns the same refund, so a retried call never refunds twice.
type RefundRequest struct {
	ClientRef string
	TxnID     string
	Amount    domain.Money
	Reason    string
}

// Refund is the rail's view of a refund.
type Refund struct {
	ID            string
	ClientRef     string
	TxnID         string
	Amount        domain.Money
	Status        Status
	FailureCode   string
	BankReference string
	UpdatedAt     time.Time
	Rail          string // which rail, when a Router chose it
}

// Refunder gives settled payments back. Rails that support undo implement
// it alongside Rail.
type Refunder interface {
	Refund(ctx context.Context, r RefundRequest) (Refund, error)
	RefundStatus(ctx context.Context, refundID string) (Refund, error)
}

// RejectedError means the rail refused the payment for good (unknown payee,
// no funds, over a limit). Retrying won't help.
type RejectedError struct{ Code, Message string }

func (e *RejectedError) Error() string {
	return "rail rejected the payment: " + e.Code + ": " + e.Message
}

// AsRejected unwraps a RejectedError.
func AsRejected(err error) (*RejectedError, bool) {
	var e *RejectedError
	ok := errors.As(err, &e)
	return e, ok
}

var (
	// ErrNotFound means the rail has no such transaction.
	ErrNotFound = errors.New("rail: transaction not found")
	// ErrRetryLater means an event arrived before the gateway can apply it.
	ErrRetryLater = errors.New("rail: not ready, retry later")
	// ErrBadEvent means an event can't be applied: an unknown payment, or
	// one whose amount or payee doesn't match what the gateway sent.
	ErrBadEvent = errors.New("rail: event does not match a payment")
)
