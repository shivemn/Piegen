package razorpay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/rail"
)

// Payer pays a Razorpay Payment Link on Razorpay's hosted page, as the
// payer whose UPI ID is vpa, and returns once the page has its answer. In
// test mode it plays the customer; see package checkout.
type Payer interface {
	Pay(ctx context.Context, linkURL, vpa string) error
}

// paymentLink is Razorpay's Payment Link entity, the fields this rail uses.
type paymentLink struct {
	ID          string          `json:"id"`
	ShortURL    string          `json:"short_url"`
	Status      string          `json:"status"` // created | partially_paid | paid | cancelled | expired
	Amount      int64           `json:"amount"`
	ReferenceID string          `json:"reference_id"`
	OrderID     string          `json:"order_id"`
	Notes       json.RawMessage `json:"notes"`
	Payments    []struct {
		PaymentID string `json:"payment_id"`
		Status    string `json:"status"`
	} `json:"payments"`
	CreatedAt int64 `json:"created_at"`
}

// paid is the link's captured payment, if it has one.
func (l paymentLink) paid() string {
	for _, p := range l.Payments {
		if p.Status == "captured" {
			return p.PaymentID
		}
	}
	return ""
}

// submitLink pays p through a Payment Link whose reference_id is
// p.ClientRef. Razorpay refuses a second link with the same reference_id,
// so a retried submit finds the first link, and the Payer runs only for a
// link nobody has tried to pay yet.
func (c *Client) submitLink(ctx context.Context, p rail.Payment, nt map[string]string) (rail.Txn, error) {
	l, err := c.linkFor(ctx, p.ClientRef)
	if err != nil {
		return rail.Txn{}, err
	}
	if l == nil {
		l = &paymentLink{}
		err = c.call(ctx, http.MethodPost, "/v1/payment_links", map[string]any{
			"amount": int64(p.Amount), "currency": "INR", "accept_partial": false,
			"reference_id": p.ClientRef, "description": or(clip(p.Note, 2000), "Piegen payment"),
			"customer": map[string]string{"name": "Piegen agent", "email": or(c.Email, "payer@example.com"),
				"contact": "+91" + or(c.Contact, "9000090000")},
			"notify":    map[string]bool{"sms": false, "email": false},
			"notes":     nt,
			"expire_by": time.Now().Add(20 * time.Minute).Unix(), // Razorpay's minimum is 15
		}, l)
		if rj, ok := rail.AsRejected(err); ok && rj.Code == "BAD_REQUEST_ERROR" {
			// Most likely another submit made the link first: find it.
			if found, ferr := c.linkFor(ctx, p.ClientRef); ferr == nil && found != nil {
				l, err = found, nil
			}
		}
		if err != nil {
			return rail.Txn{}, err
		}
	}
	if l.Amount != int64(p.Amount) {
		return rail.Txn{}, fmt.Errorf("%w: link %s is for %d paise, not %d", rail.ErrBadEvent, l.ID, l.Amount, p.Amount)
	}

	attempts, err := c.attempts(ctx, l)
	if err != nil {
		return rail.Txn{}, err
	}
	if l.Status == "created" && len(attempts) == 0 {
		payCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
		perr := c.Checkout.Pay(payCtx, l.ShortURL, c.payer(p.Amount))
		cancel()
		if perr != nil {
			// The page may have paid before it failed; the status check
			// below, and the reconciler after it, find out.
			c.logf("razorpay checkout did not finish", "link", l.ID, "err", perr)
		}
	}
	t, err := c.settle(ctx, l.ID)
	if err != nil || t.Status != rail.Pending {
		return t, err
	}
	// Still unpaid after a payer's attempt that failed: close the link so
	// nothing can pay it later, and report the failure.
	if attempts, err = c.attempts(ctx, l); err == nil && len(attempts) > 0 && allFailed(attempts) {
		var cl paymentLink
		if err := c.call(ctx, http.MethodPost, "/v1/payment_links/"+url.PathEscape(l.ID)+"/cancel", map[string]any{}, &cl); err != nil {
			return t, nil // maybe paid meanwhile; the next status check says
		}
		return c.linkStatus(ctx, l.ID)
	}
	return t, nil
}

// linkStatus reads a Payment Link as the gateway's transaction: paid is
// settled; cancelled or expired is failed, with the last attempt's reason.
func (c *Client) linkStatus(ctx context.Context, id string) (rail.Txn, error) {
	l, err := c.link(ctx, id)
	if err != nil {
		return rail.Txn{}, err
	}
	if l.Status == "created" { // an authorised attempt waits to be captured
		attempts, err := c.attempts(ctx, &l)
		if err != nil {
			return rail.Txn{}, err
		}
		for _, a := range attempts {
			if a.Status == "authorized" {
				if _, err := c.Status(ctx, a.ID); err != nil { // captures it
					return rail.Txn{}, err
				}
				if l, err = c.link(ctx, id); err != nil {
					return rail.Txn{}, err
				}
				break
			}
		}
	}
	n := notes(l.Notes)
	t := rail.Txn{ID: l.ID, ClientRef: or(l.ReferenceID, n["client_ref"]), PayeeVPA: n["payee_vpa"],
		Amount: domain.Money(l.Amount), UpdatedAt: time.Unix(l.CreatedAt, 0).UTC(), Status: rail.Pending}
	switch l.Status {
	case "paid":
		t.Status = rail.Settled
		if pid := l.paid(); pid != "" {
			var p payment
			if err := c.call(ctx, http.MethodGet, "/v1/payments/"+url.PathEscape(pid), nil, &p); err == nil {
				t.BankReference = or(p.AcquirerData.RRN, pid)
			}
		}
	case "cancelled", "expired":
		t.Status, t.FailureCode = rail.Failed, "LINK_"+map[string]string{"cancelled": "CANCELLED", "expired": "EXPIRED"}[l.Status]
		if attempts, err := c.attempts(ctx, &l); err == nil && len(attempts) > 0 {
			t.FailureCode = failureCode(latest(attempts))
		}
	case "partially_paid": // partial payments are off, so this shouldn't happen
		return rail.Txn{}, fmt.Errorf("razorpay: link %s is partially paid", l.ID)
	}
	return t, nil
}

func (c *Client) link(ctx context.Context, id string) (paymentLink, error) {
	var l paymentLink
	err := c.call(ctx, http.MethodGet, "/v1/payment_links/"+url.PathEscape(id), nil, &l)
	return l, err
}

func (c *Client) linkFor(ctx context.Context, ref string) (*paymentLink, error) {
	var list struct {
		PaymentLinks []paymentLink `json:"payment_links"`
	}
	err := c.call(ctx, http.MethodGet, "/v1/payment_links?reference_id="+url.QueryEscape(ref), nil, &list)
	if errors.Is(err, rail.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for _, l := range list.PaymentLinks {
		if l.ReferenceID == ref {
			return &l, nil
		}
	}
	return nil, nil
}

// attempts lists every payment tried against the link, failed ones too
// (the link itself lists only captured payments).
func (c *Client) attempts(ctx context.Context, l *paymentLink) ([]payment, error) {
	if l.OrderID == "" {
		full, err := c.link(ctx, l.ID)
		if err != nil {
			return nil, err
		}
		if full.OrderID == "" {
			return nil, nil // no one has opened the checkout yet
		}
		l.OrderID = full.OrderID
	}
	var list struct{ Items []payment }
	if err := c.call(ctx, http.MethodGet, "/v1/orders/"+url.PathEscape(l.OrderID)+"/payments", nil, &list); err != nil {
		return nil, err
	}
	return list.Items, nil
}

func allFailed(ps []payment) bool {
	for _, p := range ps {
		if p.Status != "failed" {
			return false
		}
	}
	return true
}

func latest(ps []payment) payment {
	out := ps[0]
	for _, p := range ps {
		if p.CreatedAt > out.CreatedAt {
			out = p
		}
	}
	return out
}

func (c *Client) logf(msg string, args ...any) {
	if c.Log != nil {
		c.Log.Warn(msg, args...)
	}
}
