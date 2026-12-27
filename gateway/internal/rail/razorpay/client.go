// Package razorpay is a rail on Razorpay's test mode: the gateway pays a
// merchant by creating an order on the merchant's Razorpay account and a
// UPI payment against it, then reads the result, captures it and refunds it
// through Razorpay's API, and takes Razorpay's signed webhooks.
//
// Razorpay is a merchant-side gateway, so the payer side is simulated: in
// test mode the payer is one of Razorpay's test UPI IDs (success@razorpay,
// or failure@razorpay with a reserved amount). See ReservedFailures.
//
// There are two ways to pay. Server-to-server (the default) creates the UPI
// payment through the API, but Razorpay enables that per account on
// request. Checkout (Client.Checkout set) creates a Payment Link instead and
// has a Payer, a headless browser, pay it on Razorpay's own page.
package razorpay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/rail"
	"github.com/shivemn/piegen/gateway/internal/tracing"
)

// ReservedFailures are the amounts (in paise) that Razorpay's test mode
// fails when the payer is failure@razorpay, with what each one simulates.
// The client pays as failure@razorpay for these amounts, so a test can make
// a payment fail on purpose; every other amount pays as success@razorpay.
var ReservedFailures = map[domain.Money]string{
	104: "bank technical error",
	201: "insufficient funds",
	204: "wrong UPI PIN",
	301: "collect request expired",
	302: "payer declined",
	404: "declined by the bank's risk check",
}

// Client calls Razorpay's API with one merchant account's keys.
type Client struct {
	KeyID, KeySecret string
	BaseURL          string       // default https://api.razorpay.com
	HTTP             *http.Client // default: 10 s timeout

	// Merchants are the payees this rail serves. In test mode they all
	// settle into the one Razorpay account; which merchant was paid travels
	// in the order's and payment's notes.
	Merchants []rail.Payee

	// PayerVPA picks the payer's test UPI ID. Default: failure@razorpay for
	// ReservedFailures amounts, success@razorpay otherwise.
	PayerVPA func(amount domain.Money) string

	// Contact details Razorpay requires on a server-to-server payment. The
	// defaults are placeholders: in test mode no one is contacted.
	Email, Contact, IP, Referer, UserAgent string

	// Checkout, if set, pays through a Payment Link on Razorpay's hosted
	// page instead of the server-to-server API. See links.go.
	Checkout Payer

	// Wait is how long Submit and Refund poll for the result before
	// returning a pending one (default 10 s; 0 below means the default,
	// negative means don't wait). Webhooks or the reconciler finish the rest.
	Wait time.Duration
	Poll time.Duration // default 500 ms

	Log *slog.Logger // optional
}

var (
	_ rail.Full  = (*Client)(nil)
	_ rail.Owner = (*Client)(nil)
)

func (c *Client) Name() string { return "razorpay" }

// Owns reports whether id is a Razorpay payment or refund id.
func (c *Client) Owns(id string) bool {
	return strings.HasPrefix(id, "pay_") || strings.HasPrefix(id, "rfnd_") || strings.HasPrefix(id, "plink_")
}

// Payees lists the merchants this rail serves.
func (c *Client) Payees(context.Context) ([]rail.Payee, error) {
	return append([]rail.Payee(nil), c.Merchants...), nil
}

// payment is Razorpay's payment entity, the fields this rail uses.
type payment struct {
	ID               string          `json:"id"`
	Amount           int64           `json:"amount"`
	Currency         string          `json:"currency"`
	Status           string          `json:"status"` // created | authorized | captured | refunded | failed
	OrderID          string          `json:"order_id"`
	Notes            json.RawMessage `json:"notes"`
	ErrorCode        string          `json:"error_code"`
	ErrorReason      string          `json:"error_reason"`
	ErrorDescription string          `json:"error_description"`
	AcquirerData     struct {
		RRN string `json:"rrn"`
	} `json:"acquirer_data"`
	CreatedAt int64 `json:"created_at"`
}

// refund is Razorpay's refund entity.
type refund struct {
	ID           string          `json:"id"`
	Amount       int64           `json:"amount"`
	PaymentID    string          `json:"payment_id"`
	Receipt      string          `json:"receipt"`
	Notes        json.RawMessage `json:"notes"`
	Status       string          `json:"status"` // pending | processed | failed
	AcquirerData struct {
		RRN string `json:"rrn"`
		ARN string `json:"arn"`
	} `json:"acquirer_data"`
	CreatedAt int64 `json:"created_at"`
}

type order struct {
	ID      string `json:"id"`
	Amount  int64  `json:"amount"`
	Receipt string `json:"receipt"`
	Status  string `json:"status"`
}

// notes reads Razorpay notes, which come as an object, or [] when empty.
func notes(raw json.RawMessage) map[string]string {
	m := map[string]string{}
	_ = json.Unmarshal(raw, &m)
	return m
}

func (p payment) txn() (rail.Txn, error) {
	n := notes(p.Notes)
	t := rail.Txn{
		ID: p.ID, ClientRef: n["client_ref"], PayeeVPA: n["payee_vpa"], Amount: domain.Money(p.Amount),
		BankReference: p.AcquirerData.RRN, UpdatedAt: time.Unix(p.CreatedAt, 0).UTC(),
	}
	switch p.Status {
	case "created", "authorized":
		t.Status = rail.Pending
	case "captured", "refunded": // refunded: it settled, and was given back since
		t.Status = rail.Settled
	case "failed":
		t.Status = rail.Failed
		t.FailureCode = failureCode(p)
	default:
		return rail.Txn{}, fmt.Errorf("razorpay: unknown payment status %q", p.Status)
	}
	return t, nil
}

func failureCode(p payment) string {
	code := p.ErrorReason
	if code == "" {
		code = p.ErrorCode
	}
	if code == "" {
		code = "payment_failed"
	}
	return strings.ToUpper(code)
}

func (r refund) refund() (rail.Refund, error) {
	n := notes(r.Notes)
	ref := r.Receipt
	if ref == "" {
		ref = n["client_ref"]
	}
	txn := r.PaymentID
	if n["txn_id"] != "" { // a Payment Link's: the gateway knows the payment by the link's id
		txn = n["txn_id"]
	}
	bank := r.AcquirerData.ARN
	if bank == "" {
		bank = r.AcquirerData.RRN
	}
	out := rail.Refund{ID: r.ID, ClientRef: ref, TxnID: txn, Amount: domain.Money(r.Amount),
		BankReference: bank, UpdatedAt: time.Unix(r.CreatedAt, 0).UTC()}
	switch r.Status {
	case "pending":
		out.Status = rail.Pending
	case "processed":
		out.Status = rail.Settled
	case "failed":
		out.Status, out.FailureCode = rail.Failed, "REFUND_FAILED"
	default:
		return rail.Refund{}, fmt.Errorf("razorpay: unknown refund status %q", r.Status)
	}
	return out, nil
}

// Submit pays p.PayeeVPA: an order whose receipt is p.ClientRef, and a UPI
// payment against it from the test payer. A repeat for the same ClientRef
// finds that order and returns its payment instead of paying again.
func (c *Client) Submit(ctx context.Context, p rail.Payment) (rail.Txn, error) {
	if !c.serves(p.PayeeVPA) {
		return rail.Txn{}, &rail.RejectedError{Code: "UNKNOWN_PAYEE", Message: p.PayeeVPA + " is not a merchant on this Razorpay account"}
	}
	if p.Amount < 100 {
		return rail.Txn{}, &rail.RejectedError{Code: "AMOUNT_TOO_SMALL", Message: "Razorpay's minimum is ₹1.00"}
	}
	if len(p.ClientRef) > 40 {
		return rail.Txn{}, fmt.Errorf("razorpay: client_ref %q is over the receipt's 40 characters", p.ClientRef)
	}
	nt := map[string]string{"client_ref": p.ClientRef, "payee_vpa": p.PayeeVPA, "note": clip(p.Note, 250)}
	if c.Checkout != nil {
		return c.submitLink(ctx, p, nt)
	}

	o, err := c.orderFor(ctx, p.ClientRef)
	if err != nil {
		return rail.Txn{}, err
	}
	if o != nil {
		if o.Amount != int64(p.Amount) {
			return rail.Txn{}, fmt.Errorf("%w: order %s is for %d paise, not %d", rail.ErrBadEvent, o.ID, o.Amount, p.Amount)
		}
		var list struct{ Items []payment }
		if err := c.call(ctx, http.MethodGet, "/v1/orders/"+o.ID+"/payments", nil, &list); err != nil {
			return rail.Txn{}, err
		}
		if len(list.Items) > 0 {
			latest := list.Items[0]
			for _, it := range list.Items {
				if it.CreatedAt > latest.CreatedAt {
					latest = it
				}
			}
			return c.settle(ctx, latest.ID)
		}
	} else {
		o = &order{}
		err := c.call(ctx, http.MethodPost, "/v1/orders", map[string]any{
			"amount": int64(p.Amount), "currency": "INR", "receipt": p.ClientRef, "notes": nt,
			"payment_capture": true,
		}, o)
		if err != nil {
			return rail.Txn{}, err
		}
	}

	payer := c.payer(p.Amount)
	var created struct {
		ID         string `json:"id"`
		RazorpayID string `json:"razorpay_payment_id"`
	}
	err = c.call(ctx, http.MethodPost, "/v1/payments/create/upi", map[string]any{
		"amount": int64(p.Amount), "currency": "INR", "order_id": o.ID, "method": "upi",
		"email": or(c.Email, "payer@example.com"), "contact": or(c.Contact, "9000090000"),
		"description": clip(p.Note, 250), "notes": nt,
		"ip": or(c.IP, "127.0.0.1"), "referer": or(c.Referer, "https://github.com/shivemn/piegen"),
		"user_agent": or(c.UserAgent, "piegen-gateway"),
		"upi":        map[string]any{"flow": "collect", "vpa": payer, "expiry_time": 5},
	}, &created)
	if err != nil {
		return rail.Txn{}, err
	}
	id := or(created.RazorpayID, created.ID)
	if id == "" {
		return rail.Txn{}, errors.New("razorpay: create payment returned no payment id")
	}
	return c.settle(ctx, id)
}

// settle reads the payment until it is captured or failed, or Wait passes.
func (c *Client) settle(ctx context.Context, id string) (rail.Txn, error) {
	deadline := time.Now().Add(c.wait())
	for {
		t, err := c.Status(ctx, id)
		if err != nil || t.Status != rail.Pending || !time.Now().Before(deadline) {
			return t, err
		}
		select {
		case <-ctx.Done():
			return t, nil
		case <-time.After(c.poll()):
		}
	}
}

// Status reads a payment, capturing it if it is only authorised.
func (c *Client) Status(ctx context.Context, txnID string) (rail.Txn, error) {
	if strings.HasPrefix(txnID, "plink_") {
		return c.linkStatus(ctx, txnID)
	}
	var p payment
	if err := c.call(ctx, http.MethodGet, "/v1/payments/"+url.PathEscape(txnID), nil, &p); err != nil {
		return rail.Txn{}, err
	}
	if p.Status == "authorized" {
		var cp payment
		err := c.call(ctx, http.MethodPost, "/v1/payments/"+url.PathEscape(txnID)+"/capture",
			map[string]any{"amount": p.Amount, "currency": or(p.Currency, "INR")}, &cp)
		switch {
		case err == nil:
			p = cp
		case isRejected(err): // captured meanwhile (a webhook, or auto-capture): read it again
			if err := c.call(ctx, http.MethodGet, "/v1/payments/"+url.PathEscape(txnID), nil, &p); err != nil {
				return rail.Txn{}, err
			}
		default:
			return rail.Txn{}, err
		}
	}
	return p.txn()
}

// Refund gives a captured payment back. The refund's receipt is
// r.ClientRef: a repeat finds that refund instead of refunding twice.
func (c *Client) Refund(ctx context.Context, r rail.RefundRequest) (rail.Refund, error) {
	if len(r.ClientRef) > 40 {
		return rail.Refund{}, fmt.Errorf("razorpay: refund client_ref %q is over the receipt's 40 characters", r.ClientRef)
	}
	payID, nt := r.TxnID, map[string]string{"client_ref": r.ClientRef, "reason": clip(r.Reason, 250)}
	if strings.HasPrefix(r.TxnID, "plink_") {
		l, err := c.link(ctx, r.TxnID)
		if err != nil {
			return rail.Refund{}, err
		}
		if payID = l.paid(); payID == "" {
			return rail.Refund{}, &rail.RejectedError{Code: "NOT_PAID", Message: r.TxnID + " has no captured payment to refund"}
		}
		nt["txn_id"] = r.TxnID
	}
	var list struct{ Items []refund }
	if err := c.call(ctx, http.MethodGet, "/v1/payments/"+url.PathEscape(payID)+"/refunds?count=100", nil, &list); err != nil {
		return rail.Refund{}, err
	}
	for _, it := range list.Items {
		if it.Receipt == r.ClientRef {
			return c.refunded(ctx, it.ID)
		}
	}
	var rf refund
	err := c.call(ctx, http.MethodPost, "/v1/payments/"+url.PathEscape(payID)+"/refund", map[string]any{
		"amount": int64(r.Amount), "speed": "normal", "receipt": r.ClientRef, "notes": nt,
	}, &rf)
	if err != nil {
		return rail.Refund{}, err
	}
	if rf.Status != "pending" {
		return rf.refund()
	}
	return c.refunded(ctx, rf.ID)
}

// refunded reads a refund until it is processed or failed, or Wait passes.
func (c *Client) refunded(ctx context.Context, id string) (rail.Refund, error) {
	deadline := time.Now().Add(c.wait())
	for {
		rf, err := c.RefundStatus(ctx, id)
		if err != nil || rf.Status != rail.Pending || !time.Now().Before(deadline) {
			return rf, err
		}
		select {
		case <-ctx.Done():
			return rf, nil
		case <-time.After(c.poll()):
		}
	}
}

// RefundStatus reads a refund.
func (c *Client) RefundStatus(ctx context.Context, refundID string) (rail.Refund, error) {
	var rf refund
	if err := c.call(ctx, http.MethodGet, "/v1/refunds/"+url.PathEscape(refundID), nil, &rf); err != nil {
		return rail.Refund{}, err
	}
	return rf.refund()
}

func (c *Client) orderFor(ctx context.Context, receipt string) (*order, error) {
	var list struct{ Items []order }
	if err := c.call(ctx, http.MethodGet, "/v1/orders?receipt="+url.QueryEscape(receipt), nil, &list); err != nil {
		return nil, err
	}
	for _, o := range list.Items {
		if o.Receipt == receipt {
			return &o, nil
		}
	}
	return nil, nil
}

func (c *Client) serves(vpa string) bool {
	for _, m := range c.Merchants {
		if strings.EqualFold(m.VPA, vpa) {
			return true
		}
	}
	return false
}

func (c *Client) payer(amount domain.Money) string {
	if c.PayerVPA != nil {
		return c.PayerVPA(amount)
	}
	if _, ok := ReservedFailures[amount]; ok {
		return "failure@razorpay"
	}
	return "success@razorpay"
}

// apiError is Razorpay's error body.
type apiError struct {
	Error struct {
		Code        string `json:"code"`
		Description string `json:"description"`
		Reason      string `json:"reason"`
		Field       string `json:"field"`
	} `json:"error"`
}

func isRejected(err error) bool {
	_, ok := rail.AsRejected(err)
	return ok
}

func (c *Client) call(ctx context.Context, method, path string, in, out any) error {
	ctx, span := tracing.Child(ctx, method+" razorpay "+strings.SplitN(path, "?", 2)[0], tracing.Client)
	defer span.End()
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	base := or(c.BaseURL, "https://api.razorpay.com")
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(base, "/")+path, body)
	if err != nil {
		span.Fail(err)
		return err
	}
	req.SetBasicAuth(c.KeyID, c.KeySecret)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		span.Fail(err)
		return fmt.Errorf("razorpay %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	span.Set("http.response.status_code", resp.StatusCode)
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 == 2 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("razorpay: bad JSON from %s: %w", path, err)
		}
		return nil
	}
	var e apiError
	_ = json.Unmarshal(raw, &e)
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return rail.ErrNotFound
	case resp.StatusCode == http.StatusUnauthorized:
		return errors.New("razorpay: the API keys were refused (check PIEGEN_RAZORPAY_KEY_ID and PIEGEN_RAZORPAY_KEY_SECRET)")
	case resp.StatusCode == http.StatusBadRequest:
		// A request Razorpay won't accept: retrying the same one won't help.
		if strings.Contains(strings.ToLower(e.Error.Description), "does not exist") {
			return rail.ErrNotFound
		}
		code := or(e.Error.Reason, e.Error.Code)
		if code == "" || code == "NA" {
			code = e.Error.Code
		}
		msg := method + " " + strings.SplitN(path, "?", 2)[0] + ": " + e.Error.Description
		if e.Error.Field != "" {
			msg += " (field " + e.Error.Field + ")"
		}
		return &rail.RejectedError{Code: strings.ToUpper(or(code, "BAD_REQUEST_ERROR")), Message: msg}
	default:
		span.Fail(fmt.Errorf("razorpay answered %d", resp.StatusCode))
		return fmt.Errorf("razorpay %s %s: HTTP %d: %s", method, path, resp.StatusCode, e.Error.Description)
	}
}

func (c *Client) wait() time.Duration {
	switch {
	case c.Wait < 0:
		return 0
	case c.Wait == 0:
		return 10 * time.Second
	}
	return c.Wait
}

func (c *Client) poll() time.Duration {
	if c.Poll > 0 {
		return c.Poll
	}
	return 500 * time.Millisecond
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
