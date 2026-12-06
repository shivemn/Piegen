package sim

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/shivemn/piegen/railsim/internal/tracing"
	"github.com/shivemn/piegen/railsim/webhook"
)

// Event is the body of every webhook call. Data holds a Txn for payment.*
// events and a Refund for refund.* events.
type Event struct {
	ID        string          `json:"id"`
	Type      string          `json:"type"` // payment.succeeded | payment.failed | refund.succeeded | refund.failed
	CreatedAt time.Time       `json:"created_at"`
	Data      json.RawMessage `json:"data"`
}

// WebhookSender posts signed events to one URL, retrying with backoff.
// Delivery is at-least-once: a receiver must ignore an event ID it has seen.
type WebhookSender struct {
	URL         string
	Secret      []byte
	Client      *http.Client
	MaxAttempts int           // default 5
	BaseBackoff time.Duration // default 200ms, doubled each retry
	Log         *slog.Logger
	Tracer      *tracing.Tracer // optional: a span per delivery of a traced payment

	wg        sync.WaitGroup
	initOnce  sync.Once
	closeOnce sync.Once
	stop      chan struct{}
}

// TxnSettled turns a settled transaction into an event and sends it in the background.
func (w *WebhookSender) TxnSettled(t Txn, copies int) {
	typ := "payment.succeeded"
	if t.Status == StatusFailure {
		typ = "payment.failed"
	}
	w.queue(typ, t.UpdatedAt, t, copies, t.trace)
}

// RefundSettled sends a refund.succeeded (or refund.failed) event in the background.
func (w *WebhookSender) RefundSettled(r Refund, copies int) {
	typ := "refund.succeeded"
	if r.Status == StatusFailure {
		typ = "refund.failed"
	}
	w.queue(typ, r.UpdatedAt, r, copies, "")
}

// queue sends the event copies times, one after another, all with the same ID.
func (w *WebhookSender) queue(typ string, at time.Time, data any, copies int, trace string) {
	raw, err := json.Marshal(data)
	if err != nil {
		w.log().Error("webhook: cannot encode event data", "type", typ, "err", err)
		return
	}
	ev := Event{ID: newID("evt"), Type: typ, CreatedAt: at, Data: raw}

	w.init()
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		for range max(copies, 1) {
			_ = w.send(ev, trace)
		}
	}()
}

// Send delivers one event, retrying on network errors and non-2xx answers.
func (w *WebhookSender) Send(ev Event) error { return w.send(ev, "") }

// send delivers ev; with a traceparent, as part of that trace.
func (w *WebhookSender) send(ev Event, trace string) error {
	w.init()
	body, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	attempts, backoff := w.MaxAttempts, w.BaseBackoff
	if attempts <= 0 {
		attempts = 5
	}
	if backoff <= 0 {
		backoff = 200 * time.Millisecond
	}

	var lastErr error
	for i := 1; i <= attempts; i++ {
		lastErr = w.post(body, ev.Type, i, trace)
		if lastErr == nil {
			return nil
		}
		w.log().Warn("webhook attempt failed", "event", ev.ID, "attempt", i, "err", lastErr)
		if i == attempts {
			break
		}
		select {
		case <-time.After(backoff):
			backoff *= 2
		case <-w.stop:
			return fmt.Errorf("stopped before delivering %s: %w", ev.ID, lastErr)
		}
	}
	w.log().Error("webhook gave up", "event", ev.ID, "err", lastErr)
	return lastErr
}

func (w *WebhookSender) post(body []byte, typ string, attempt int, trace string) (err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if trace != "" {
		ctx = tracing.WithRemote(ctx, trace)
		var span *tracing.Span
		ctx, span = w.Tracer.Start(ctx, "POST webhook "+typ, tracing.Client)
		span.Set("railsim.attempt", attempt)
		defer func() { span.Fail(err); span.End() }()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	tracing.Inject(ctx, req.Header)
	// Signed per attempt, so a retry carries a fresh timestamp.
	req.Header.Set(webhook.Header, webhook.Sign(w.Secret, time.Now(), body))

	client := w.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("receiver answered %d", resp.StatusCode)
	}
	return nil
}

// Close stops retry waits and waits for in-flight sends to finish.
func (w *WebhookSender) Close() {
	w.init()
	w.closeOnce.Do(func() { close(w.stop) })
	w.wg.Wait()
}

// init makes the zero value usable and is safe to call from many goroutines.
func (w *WebhookSender) init() {
	w.initOnce.Do(func() { w.stop = make(chan struct{}) })
}

func (w *WebhookSender) log() *slog.Logger {
	if w.Log != nil {
		return w.Log
	}
	return slog.Default()
}
