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
)

// Client calls the simulator.
type Client struct {
	BaseURL string       // e.g. http://railsim:8090
	HTTP    *http.Client // default: 5 s timeout
}

var _ rail.Rail = (*Client)(nil)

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
	switch w.Status {
	case "PENDING":
		t.Status = rail.Pending
	case "SUCCESS":
		t.Status = rail.Settled
	case "FAILURE":
		t.Status = rail.Failed
	default:
		return rail.Txn{}, fmt.Errorf("railsim: unknown status %q", w.Status)
	}
	return t, nil
}

// Submit starts a payment, or returns the one already started for ClientRef.
func (c *Client) Submit(ctx context.Context, p rail.Payment) (rail.Txn, error) {
	body, _ := json.Marshal(map[string]any{
		"client_ref": p.ClientRef, "payer_vpa": p.PayerVPA, "payee_vpa": p.PayeeVPA,
		"amount_paise": int64(p.Amount), "note": p.Note,
	})
	return c.call(ctx, http.MethodPost, "/pay", body)
}

// Status reads a transaction.
func (c *Client) Status(ctx context.Context, txnID string) (rail.Txn, error) {
	return c.call(ctx, http.MethodGet, "/txn/"+txnID, nil)
}

func (c *Client) call(ctx context.Context, method, path string, body []byte) (rail.Txn, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+path, bytes.NewReader(body))
	if err != nil {
		return rail.Txn{}, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 5 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return rail.Txn{}, fmt.Errorf("railsim %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return rail.Txn{}, err
	}

	switch {
	case resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusAccepted:
		var w wireTxn
		if err := json.Unmarshal(raw, &w); err != nil {
			return rail.Txn{}, fmt.Errorf("railsim: bad transaction JSON: %w", err)
		}
		return w.txn()
	case resp.StatusCode == http.StatusNotFound:
		return rail.Txn{}, rail.ErrNotFound
	case resp.StatusCode == http.StatusUnprocessableEntity:
		var e struct{ Code, Message string }
		_ = json.Unmarshal(raw, &e)
		return rail.Txn{}, &rail.RejectedError{Code: e.Code, Message: e.Message}
	default:
		return rail.Txn{}, fmt.Errorf("railsim %s %s: HTTP %d", method, path, resp.StatusCode)
	}
}
