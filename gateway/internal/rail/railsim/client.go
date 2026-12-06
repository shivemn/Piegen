// Package railsim connects the gateway to the UPI simulator: a client for
// its HTTP API and a handler for its signed webhooks.
package railsim

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/rail"
	"github.com/shivemn/piegen/gateway/internal/tracing"
)

// Client calls the simulator.
type Client struct {
	BaseURL string       // e.g. http://railsim:8090
	HTTP    *http.Client // default: 5 s timeout
}

var (
	_ rail.Rail      = (*Client)(nil)
	_ rail.Refunder  = (*Client)(nil)
	_ rail.Directory = (*Client)(nil)
)

func (c *Client) Name() string { return "railsim" }

// wireTxn is the simulator's transaction JSON.
type wireTxn struct {
	ID            string    `json:"id"`
	ClientRef     string    `json:"client_ref"`
	PayeeVPA      string    `json:"payee_vpa"`
	AmountPaise   int64     `json:"amount_paise"`
	Status        string    `json:"status"` // PENDING | SUCCESS | FAILURE
	FailureCode   string    `json:"failure_code"`
	BankReference string    `json:"bank_reference"`
	UpdatedAt     time.Time `json:"updated_at"`
}

func (w wireTxn) txn() (rail.Txn, error) {
	t := rail.Txn{
		ID: w.ID, ClientRef: w.ClientRef, PayeeVPA: w.PayeeVPA, Amount: domain.Money(w.AmountPaise),
		FailureCode: w.FailureCode, BankReference: w.BankReference, UpdatedAt: w.UpdatedAt,
	}
	st, err := status(w.Status)
	if err != nil {
		return rail.Txn{}, err
	}
	t.Status = st
	return t, nil
}

// wireRefund is the simulator's refund JSON.
type wireRefund struct {
	ID            string    `json:"id"`
	ClientRef     string    `json:"client_ref"`
	TxnID         string    `json:"txn_id"`
	AmountPaise   int64     `json:"amount_paise"`
	Status        string    `json:"status"`
	FailureCode   string    `json:"failure_code"`
	BankReference string    `json:"bank_reference"`
	UpdatedAt     time.Time `json:"updated_at"`
}

func (w wireRefund) refund() (rail.Refund, error) {
	st, err := status(w.Status)
	if err != nil {
		return rail.Refund{}, err
	}
	return rail.Refund{ID: w.ID, ClientRef: w.ClientRef, TxnID: w.TxnID, Amount: domain.Money(w.AmountPaise),
		Status: st, FailureCode: w.FailureCode, BankReference: w.BankReference, UpdatedAt: w.UpdatedAt}, nil
}

func status(s string) (rail.Status, error) {
	switch s {
	case "PENDING":
		return rail.Pending, nil
	case "SUCCESS":
		return rail.Settled, nil
	case "FAILURE":
		return rail.Failed, nil
	}
	return "", fmt.Errorf("railsim: unknown status %q", s)
}

// Submit starts a payment, or returns the one already started for ClientRef.
func (c *Client) Submit(ctx context.Context, p rail.Payment) (rail.Txn, error) {
	body, _ := json.Marshal(map[string]any{
		"client_ref": p.ClientRef, "payer_vpa": p.PayerVPA, "payee_vpa": p.PayeeVPA,
		"amount_paise": int64(p.Amount), "note": p.Note,
	})
	return c.txn(ctx, http.MethodPost, "/pay", body)
}

// Status reads a transaction.
func (c *Client) Status(ctx context.Context, txnID string) (rail.Txn, error) {
	return c.txn(ctx, http.MethodGet, "/txn/"+txnID, nil)
}

// Refund starts a refund, or returns the one already started for the same
// (TxnID, ClientRef).
func (c *Client) Refund(ctx context.Context, r rail.RefundRequest) (rail.Refund, error) {
	body, _ := json.Marshal(map[string]any{
		"client_ref": r.ClientRef, "txn_id": r.TxnID, "amount_paise": int64(r.Amount), "reason": r.Reason,
	})
	return c.refund(ctx, http.MethodPost, "/refund", body)
}

// RefundStatus reads a refund.
func (c *Client) RefundStatus(ctx context.Context, refundID string) (rail.Refund, error) {
	return c.refund(ctx, http.MethodGet, "/refund/"+refundID, nil)
}

// Payees lists the simulator's merchants.
func (c *Client) Payees(ctx context.Context) ([]rail.Payee, error) {
	var w []struct{ VPA, Name, Category string }
	if err := c.call(ctx, http.MethodGet, "/payees", nil, &w); err != nil {
		return nil, err
	}
	out := make([]rail.Payee, len(w))
	for i, p := range w {
		out[i] = rail.Payee{VPA: p.VPA, Name: p.Name, Category: p.Category}
	}
	return out, nil
}

func (c *Client) txn(ctx context.Context, method, path string, body []byte) (rail.Txn, error) {
	var w wireTxn
	if err := c.call(ctx, method, path, body, &w); err != nil {
		return rail.Txn{}, err
	}
	return w.txn()
}

func (c *Client) refund(ctx context.Context, method, path string, body []byte) (rail.Refund, error) {
	var w wireRefund
	if err := c.call(ctx, method, path, body, &w); err != nil {
		return rail.Refund{}, err
	}
	return w.refund()
}

func (c *Client) call(ctx context.Context, method, path string, body []byte, out any) error {
	ctx, span := tracing.Child(ctx, method+" railsim "+path, tracing.Client)
	defer span.End()
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+path, bytes.NewReader(body))
	if err != nil {
		span.Fail(err)
		return err
	}
	tracing.Inject(ctx, req.Header)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 5 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		span.Fail(err)
		return fmt.Errorf("railsim %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	span.Set("http.response.status_code", resp.StatusCode)
	if resp.StatusCode >= 500 {
		span.Fail(fmt.Errorf("railsim answered %d", resp.StatusCode))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}

	switch {
	case resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusAccepted:
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("railsim: bad JSON from %s: %w", path, err)
		}
		return nil
	case resp.StatusCode == http.StatusNotFound:
		return rail.ErrNotFound
	case resp.StatusCode == http.StatusUnprocessableEntity:
		var e struct{ Code, Message string }
		_ = json.Unmarshal(raw, &e)
		return &rail.RejectedError{Code: e.Code, Message: e.Message}
	default:
		return fmt.Errorf("railsim %s %s: HTTP %d", method, path, resp.StatusCode)
	}
}
