package rail

import (
	"context"
	"errors"
	"strings"
)

// Full is a rail that can also refund and list its payees.
type Full interface {
	Rail
	Refunder
	Directory
}

// Owner says whether a transaction or refund id came from this rail.
type Owner interface {
	Owns(id string) bool
}

// Router sends each payment to the rail that serves its payee, and each
// status check or refund to the rail that issued the id. A mandate picks
// its rail through its payees: a mandate for Razorpay merchants pays over
// Razorpay. Default takes every payee no other rail lists, and every id no
// other rail owns.
type Router struct {
	Default Full
	Others  []Full // each must implement Owner
}

var (
	_ Rail      = (*Router)(nil)
	_ Refunder  = (*Router)(nil)
	_ Directory = (*Router)(nil)
)

// Name lists the rails, default first.
func (r *Router) Name() string {
	names := []string{r.Default.Name()}
	for _, o := range r.Others {
		names = append(names, o.Name())
	}
	return strings.Join(names, "+")
}

// Submit pays over the rail that lists the payee.
func (r *Router) Submit(ctx context.Context, p Payment) (Txn, error) {
	to, err := r.forPayee(ctx, p.PayeeVPA)
	if err != nil {
		return Txn{}, err
	}
	t, err := to.Submit(ctx, p)
	t.Rail = to.Name()
	return t, err
}

// Status asks the rail that issued txnID.
func (r *Router) Status(ctx context.Context, txnID string) (Txn, error) {
	to := r.forID(txnID)
	t, err := to.Status(ctx, txnID)
	t.Rail = to.Name()
	return t, err
}

// Refund asks the rail that moved the payment.
func (r *Router) Refund(ctx context.Context, req RefundRequest) (Refund, error) {
	to := r.forID(req.TxnID)
	rf, err := to.Refund(ctx, req)
	rf.Rail = to.Name()
	return rf, err
}

// RefundStatus asks the rail that issued refundID.
func (r *Router) RefundStatus(ctx context.Context, refundID string) (Refund, error) {
	to := r.forID(refundID)
	rf, err := to.RefundStatus(ctx, refundID)
	rf.Rail = to.Name()
	return rf, err
}

// Payees lists every rail's payees. A payee another rail lists is left out
// of the default rail's, so each payee has one rail.
func (r *Router) Payees(ctx context.Context) ([]Payee, error) {
	var out []Payee
	taken := map[string]bool{}
	for _, o := range r.Others {
		ps, err := o.Payees(ctx)
		if err != nil {
			return nil, err
		}
		for _, p := range ps {
			taken[strings.ToLower(p.VPA)] = true
		}
		out = append(out, ps...)
	}
	ps, err := r.Default.Payees(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range ps {
		if !taken[strings.ToLower(p.VPA)] {
			out = append(out, p)
		}
	}
	return out, nil
}

func (r *Router) forPayee(ctx context.Context, vpa string) (Full, error) {
	var errs []error
	for _, o := range r.Others {
		ps, err := o.Payees(ctx)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, p := range ps {
			if strings.EqualFold(p.VPA, vpa) {
				return o, nil
			}
		}
	}
	if len(errs) > 0 { // the payee might be on a rail we couldn't ask
		return nil, errors.Join(errs...)
	}
	return r.Default, nil
}

func (r *Router) forID(id string) Full {
	for _, o := range r.Others {
		if ow, ok := o.(Owner); ok && ow.Owns(id) {
			return o
		}
	}
	return r.Default
}
