// Package outbox moves events from Postgres to the event bus without losing
// any. A state change and its event are written in one transaction
// (Enqueue); a Drainer later publishes unpublished events and marks them.
//
// Delivery is at-least-once: if the process dies after publishing but before
// marking, the event is published again on restart. Each event carries a
// stable message ID ("outbox-<id>") so the broker and consumers can drop the
// repeat.
package outbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"
)

// Event is one row of the outbox.
type Event struct {
	ID      int64
	Topic   string
	Payload []byte
}

// MsgID is the deduplication key sent with the event.
func (e Event) MsgID() string { return "outbox-" + strconv.FormatInt(e.ID, 10) }

// Execer is satisfied by *sql.Tx (and *sql.DB, though an event should be
// enqueued in the same transaction as its state change).
type Execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// Enqueue records an event in the caller's transaction.
func Enqueue(ctx context.Context, tx Execer, topic string, payload any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("outbox: encode %s: %w", topic, err)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO outbox (topic, payload) VALUES ($1, $2)`, topic, b)
	return err
}

// Publisher sends one event to the broker and returns once the broker has
// acknowledged it. msgID must be used for broker-side deduplication.
type Publisher interface {
	Publish(ctx context.Context, subject, msgID string, data []byte) error
}

// Source hands out batches of unpublished events, locked so that no other
// drainer takes them until the batch ends.
type Source interface {
	Claim(ctx context.Context, limit int) (Batch, error)
}

// Batch is one claim. Commit makes MarkPublished permanent and releases the
// rows; Rollback releases them unmarked.
type Batch interface {
	Events() []Event
	MarkPublished(ctx context.Context, ids []int64) error
	Commit() error
	Rollback() error
}

// Drainer publishes the outbox.
type Drainer struct {
	Source    Source
	Publisher Publisher
	BatchSize int             // default 100
	Interval  time.Duration   // poll interval when idle; default 1s
	Wake      <-chan struct{} // optional: a nudge when new events commit (LISTEN/NOTIFY)
	Log       *slog.Logger
}

// DrainOnce claims one batch and publishes it in order. It stops at the first
// failed publish, marks what did go out, and returns the error; the rest is
// retried on the next call.
func (d *Drainer) DrainOnce(ctx context.Context) (int, error) {
	size := d.BatchSize
	if size <= 0 {
		size = 100
	}
	b, err := d.Source.Claim(ctx, size)
	if err != nil {
		return 0, fmt.Errorf("outbox claim: %w", err)
	}

	var sent []int64
	var pubErr error
	for _, ev := range b.Events() {
		if err := d.Publisher.Publish(ctx, ev.Topic, ev.MsgID(), ev.Payload); err != nil {
			pubErr = fmt.Errorf("outbox publish %d: %w", ev.ID, err)
			break
		}
		sent = append(sent, ev.ID)
	}

	if len(sent) > 0 {
		if err := b.MarkPublished(ctx, sent); err != nil {
			_ = b.Rollback()
			return 0, errors.Join(pubErr, fmt.Errorf("outbox mark: %w", err))
		}
	}
	if err := b.Commit(); err != nil {
		// Published but not marked: they will go out again, and the msgID dedupes them.
		return 0, errors.Join(pubErr, fmt.Errorf("outbox commit: %w", err))
	}
	return len(sent), pubErr
}

// Run drains until ctx ends: immediately while there is work, otherwise on
// each Wake or Interval tick. Errors are logged and retried after Interval.
func (d *Drainer) Run(ctx context.Context) error {
	interval := d.Interval
	if interval <= 0 {
		interval = time.Second
	}
	log := d.Log
	if log == nil {
		log = slog.Default()
	}
	t := time.NewTicker(interval)
	defer t.Stop()

	for {
		n, err := d.DrainOnce(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			log.Warn("outbox drain failed; will retry", "err", err)
		}
		if err == nil && n > 0 {
			continue // there may be more right now
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		case <-d.Wake:
		}
	}
}

// PGSource claims events from the outbox table with FOR UPDATE SKIP LOCKED,
// so several drainers can run without double-claiming.
type PGSource struct{ DB *sql.DB }

func (s PGSource) Claim(ctx context.Context, limit int) (Batch, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT id, topic, payload FROM outbox
		 WHERE published_at IS NULL
		 ORDER BY id
		 LIMIT $1
		 FOR UPDATE SKIP LOCKED`, limit)
	if err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	defer rows.Close()
	var evs []Event
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.Topic, &e.Payload); err != nil {
			_ = tx.Rollback()
			return nil, err
		}
		evs = append(evs, e)
	}
	if err := rows.Err(); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return &pgBatch{tx: tx, events: evs}, nil
}

type pgBatch struct {
	tx     *sql.Tx
	events []Event
}

func (b *pgBatch) Events() []Event { return b.events }
func (b *pgBatch) Commit() error   { return b.tx.Commit() }
func (b *pgBatch) Rollback() error { return b.tx.Rollback() }

func (b *pgBatch) MarkPublished(ctx context.Context, ids []int64) error {
	_, err := b.tx.ExecContext(ctx,
		`UPDATE outbox SET published_at = now(), attempts = attempts + 1, last_error = NULL
		 WHERE id = ANY($1::bigint[])`, int64Array(ids))
	return err
}

// int64Array formats ids as a Postgres array literal, which every driver can send.
func int64Array(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatInt(id, 10)
	}
	return "{" + strings.Join(parts, ",") + "}"
}
