package razorpay

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/shivemn/piegen/gateway/internal/rail"
)

// SignatureHeader carries hex(HMAC-SHA256(webhook secret, body)).
const SignatureHeader = "X-Razorpay-Signature"

// Verify checks a webhook's signature. Razorpay signs the body only, with
// no timestamp, so a captured webhook can be replayed; that is harmless
// here because applying an event twice changes nothing.
func Verify(secret []byte, signature string, body []byte) bool {
	got, err := hex.DecodeString(signature)
	if err != nil || len(secret) == 0 {
		return false
	}
	m := hmac.New(sha256.New, secret)
	m.Write(body)
	return hmac.Equal(got, m.Sum(nil))
}

// Webhook receives Razorpay's events: payments captured or failed, Payment
// Links paid, cancelled or expired, and refunds processed or failed. An
// authorised payment is captured first. A payment made through a link has
// no client_ref of its own, so its payment.* event is acknowledged and the
// link's event settles it.
type Webhook struct {
	Secret      []byte
	Client      *Client // reads and captures authorised payments
	Apply       func(ctx context.Context, t rail.Txn) error
	ApplyRefund func(ctx context.Context, r rail.Refund) error // nil: refund events are acknowledged and ignored
	Log         *slog.Logger
}

func (h *Webhook) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "unreadable body", http.StatusBadRequest)
		return
	}
	if !Verify(h.Secret, r.Header.Get(SignatureHeader), body) {
		h.log().Warn("razorpay webhook refused: bad signature")
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}
	var ev struct {
		Event   string `json:"event"`
		Payload struct {
			Payment     struct{ Entity payment }     `json:"payment"`
			Refund      struct{ Entity refund }      `json:"refund"`
			PaymentLink struct{ Entity paymentLink } `json:"payment_link"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(body, &ev); err != nil {
		http.Error(w, "bad event", http.StatusBadRequest)
		return
	}
	eventID := r.Header.Get("X-Razorpay-Event-Id")

	var apply func() (string, error)
	switch ev.Event {
	case "payment.authorized", "payment.captured", "payment.failed":
		p := ev.Payload.Payment.Entity
		apply = func() (string, error) {
			t, err := p.txn()
			if err != nil {
				return p.ID, err
			}
			if p.Status == "authorized" && h.Client != nil {
				if t, err = h.Client.Status(r.Context(), p.ID); err != nil { // captures it
					return p.ID, err
				}
			}
			return p.ID, h.Apply(r.Context(), t)
		}
	case "payment_link.paid", "payment_link.cancelled", "payment_link.expired":
		l := ev.Payload.PaymentLink.Entity
		apply = func() (string, error) {
			if h.Client == nil {
				return l.ID, nil
			}
			t, err := h.Client.linkStatus(r.Context(), l.ID) // the link's full state, with its payment
			if err != nil {
				return l.ID, err
			}
			return l.ID, h.Apply(r.Context(), t)
		}
	case "refund.processed", "refund.failed":
		if h.ApplyRefund == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		rf := ev.Payload.Refund.Entity
		apply = func() (string, error) {
			out, err := rf.refund()
			if err != nil {
				return rf.ID, err
			}
			return rf.ID, h.ApplyRefund(r.Context(), out)
		}
	default:
		w.WriteHeader(http.StatusNoContent) // an event this rail doesn't use
		return
	}

	id, err := apply()
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, rail.ErrBadEvent):
		// Not a payment this gateway made (the account may take other
		// payments too). Acknowledge it so Razorpay doesn't retry forever.
		h.log().Warn("razorpay webhook is not for a gateway payment", "event", eventID, "rail_id", id, "err", err)
		w.WriteHeader(http.StatusNoContent)
	default:
		// Razorpay retries non-2xx answers, which covers ErrRetryLater too.
		h.log().Error("razorpay webhook apply failed", "event", eventID, "rail_id", id, "err", err)
		http.Error(w, "not applied", http.StatusServiceUnavailable)
	}
}

func (h *Webhook) log() *slog.Logger {
	if h.Log != nil {
		return h.Log
	}
	return slog.Default()
}
