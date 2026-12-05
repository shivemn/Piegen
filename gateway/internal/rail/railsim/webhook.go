package railsim

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/shivemn/piegen/gateway/internal/rail"
)

// SignatureHeader carries t=<unix>,v1=<hex HMAC-SHA256(secret, "<t>.<body>")>,
// the same scheme as railsim/webhook (kept in step by a shared test vector).
const SignatureHeader = "Railsim-Signature"

var errSignature = errors.New("railsim webhook: bad signature")

// Verify checks a webhook signature and its age.
func Verify(secret []byte, header string, body []byte, now time.Time, tolerance time.Duration) error {
	var ts string
	var sigs [][]byte
	for _, part := range strings.Split(header, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			return fmt.Errorf("%w: malformed header", errSignature)
		}
		switch k {
		case "t":
			ts = v
		case "v1":
			if b, err := hex.DecodeString(v); err == nil {
				sigs = append(sigs, b)
			}
		}
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || len(sigs) == 0 {
		return fmt.Errorf("%w: need t and v1", errSignature)
	}
	if age := now.Sub(time.Unix(sec, 0)); age > tolerance || age < -tolerance {
		return fmt.Errorf("%w: timestamp outside tolerance", errSignature)
	}
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(ts + "."))
	m.Write(body)
	want := m.Sum(nil)
	for _, s := range sigs {
		if hmac.Equal(s, want) {
			return nil
		}
	}
	return errSignature
}

// Webhook receives the simulator's events and hands each settled or failed
// payment to Apply, and each settled or failed refund to ApplyRefund.
// Duplicates are expected: both are idempotent.
type Webhook struct {
	Secret      []byte
	Apply       func(ctx context.Context, t rail.Txn) error
	ApplyRefund func(ctx context.Context, r rail.Refund) error // nil: refund events are acknowledged and ignored
	Now         func() time.Time
	Tolerance   time.Duration // default 5 minutes
	Log         *slog.Logger
}

func (h *Webhook) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "unreadable body", http.StatusBadRequest)
		return
	}
	now, tol := time.Now(), h.Tolerance
	if h.Now != nil {
		now = h.Now()
	}
	if tol == 0 {
		tol = 5 * time.Minute
	}
	if err := Verify(h.Secret, r.Header.Get(SignatureHeader), body, now, tol); err != nil {
		h.log().Warn("webhook refused", "err", err)
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}

	var ev struct {
		ID   string          `json:"id"`
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &ev); err != nil {
		http.Error(w, "bad event", http.StatusBadRequest)
		return
	}
	var apply func() (string, error)
	switch ev.Type {
	case "payment.succeeded", "payment.failed":
		var wt wireTxn
		err := json.Unmarshal(ev.Data, &wt)
		t, terr := wt.txn()
		if err != nil || terr != nil {
			http.Error(w, "bad transaction", http.StatusBadRequest)
			return
		}
		apply = func() (string, error) { return t.ID, h.Apply(r.Context(), t) }
	case "refund.succeeded", "refund.failed":
		if h.ApplyRefund == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var wr wireRefund
		err := json.Unmarshal(ev.Data, &wr)
		rf, rerr := wr.refund()
		if err != nil || rerr != nil {
			http.Error(w, "bad refund", http.StatusBadRequest)
			return
		}
		apply = func() (string, error) { return rf.ID, h.ApplyRefund(r.Context(), rf) }
	default:
		w.WriteHeader(http.StatusNoContent) // an event type this gateway doesn't use
		return
	}

	id, err := apply()
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, rail.ErrRetryLater):
		w.Header().Set("Retry-After", "1")
		http.Error(w, "not ready", http.StatusServiceUnavailable)
	case errors.Is(err, rail.ErrBadEvent):
		h.log().Error("webhook does not match a payment", "event", ev.ID, "rail_id", id, "err", err)
		http.Error(w, "does not match a payment", http.StatusUnprocessableEntity)
	default:
		h.log().Error("webhook apply failed", "event", ev.ID, "rail_id", id, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}

func (h *Webhook) log() *slog.Logger {
	if h.Log != nil {
		return h.Log
	}
	return slog.Default()
}
