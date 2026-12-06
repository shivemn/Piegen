// Package stream sends each user their events live, as Server-Sent Events.
//
// The source is the outbox table: every state change is written there in
// the same transaction as the change, and a trigger NOTIFYs piegen_outbox.
// Each gateway instance LISTENs on one connection, reads new rows when
// notified (and every second, in case a notification is missed), and hands
// each event to the streams of the user who owns it. A stream that falls
// behind is closed; the browser reconnects with Last-Event-ID and the
// missed events are replayed from the table.
package stream

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
)

// Event is one outbox row.
type Event struct {
	ID      int64
	Topic   string
	Payload json.RawMessage
	At      time.Time
}

// Owners maps an agent to its user.
type Owners interface {
	Owner(ctx context.Context, agentID string) (string, error)
}

// Hub fans outbox events out to subscribers.
type Hub struct {
	DB     *sql.DB
	Owners Owners
	Poll   time.Duration // fallback poll interval (default 1 s)
	Buffer int           // events a slow stream may fall behind by before it is closed (default 256)
	Log    *slog.Logger

	mu     sync.Mutex
	subs   map[*Sub]struct{}
	last   int64
	owners map[string]string // agent -> user
}

// Sub is one open stream.
type Sub struct {
	User string
	C    chan Event
	done chan struct{} // closed when the hub drops the stream
	once sync.Once
}

// Dropped is closed when the hub gave up on a slow stream.
func (s *Sub) Dropped() <-chan struct{} { return s.done }

func (s *Sub) drop() { s.once.Do(func() { close(s.done) }) }

// Subscribe opens a stream of the user's events from now on.
func (h *Hub) Subscribe(userID string) *Sub {
	n := h.Buffer
	if n <= 0 {
		n = 256
	}
	s := &Sub{User: userID, C: make(chan Event, n), done: make(chan struct{})}
	h.mu.Lock()
	if h.subs == nil {
		h.subs = map[*Sub]struct{}{}
	}
	h.subs[s] = struct{}{}
	h.mu.Unlock()
	return s
}

// Unsubscribe closes a stream.
func (h *Hub) Unsubscribe(s *Sub) {
	h.mu.Lock()
	delete(h.subs, s)
	h.mu.Unlock()
	s.drop()
}

// Run listens for new outbox rows until ctx ends, reconnecting on errors.
func (h *Hub) Run(ctx context.Context) error {
	if err := h.DB.QueryRowContext(ctx, `SELECT COALESCE(max(id), 0) FROM outbox`).Scan(&h.last); err != nil {
		return fmt.Errorf("stream: start: %w", err)
	}
	backoff := time.Second
	for ctx.Err() == nil {
		err := h.listen(ctx)
		if ctx.Err() != nil {
			break
		}
		h.log().Warn("stream: listener stopped; reconnecting", "err", err, "in", backoff)
		select {
		case <-ctx.Done():
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
	return ctx.Err()
}

func (h *Hub) listen(ctx context.Context) error {
	conn, err := h.DB.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return conn.Raw(func(dc any) error {
		sc, ok := dc.(*stdlib.Conn)
		if !ok {
			return fmt.Errorf("stream: not a pgx connection (%T)", dc)
		}
		pc := sc.Conn()
		if _, err := pc.Exec(ctx, "LISTEN piegen_outbox"); err != nil {
			return err
		}
		poll := h.Poll
		if poll <= 0 {
			poll = time.Second
		}
		for {
			if err := h.fetch(ctx); err != nil {
				return err
			}
			wait, cancel := context.WithTimeout(ctx, poll)
			_, err := pc.WaitForNotification(wait)
			cancel()
			if err != nil && ctx.Err() == nil && !errors.Is(err, context.DeadlineExceeded) {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
	})
}

// fetch reads the rows after the last one seen and delivers them.
func (h *Hub) fetch(ctx context.Context) error {
	for {
		evs, err := h.after(ctx, h.last, 500)
		if err != nil {
			return err
		}
		for _, ev := range evs {
			h.deliver(ctx, ev)
			h.last = ev.ID
		}
		if len(evs) < 500 {
			return nil
		}
	}
}

func (h *Hub) after(ctx context.Context, id int64, limit int) ([]Event, error) {
	rows, err := h.DB.QueryContext(ctx, `SELECT id, topic, payload, created_at FROM outbox WHERE id > $1 ORDER BY id LIMIT $2`, id, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var ev Event
		if err := rows.Scan(&ev.ID, &ev.Topic, &ev.Payload, &ev.At); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (h *Hub) deliver(ctx context.Context, ev Event) {
	user := h.UserOf(ctx, ev)
	if user == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.subs {
		if s.User != user {
			continue
		}
		select {
		case s.C <- ev:
		default: // too far behind: drop it; it catches up from the table on reconnect
			delete(h.subs, s)
			s.drop()
		}
	}
}

// UserOf says whose event this is: its user_id, or its agent's user.
func (h *Hub) UserOf(ctx context.Context, ev Event) string {
	var p struct {
		UserID  string `json:"user_id"`
		AgentID string `json:"agent_id"`
	}
	if json.Unmarshal(ev.Payload, &p) != nil {
		return ""
	}
	if p.UserID != "" {
		return p.UserID
	}
	if p.AgentID == "" || h.Owners == nil {
		return ""
	}
	h.mu.Lock()
	user, ok := h.owners[p.AgentID]
	h.mu.Unlock()
	if ok {
		return user
	}
	user, err := h.Owners.Owner(ctx, p.AgentID)
	if err != nil {
		return ""
	}
	h.mu.Lock()
	if h.owners == nil {
		h.owners = map[string]string{}
	}
	h.owners[p.AgentID] = user // an agent never changes owner
	h.mu.Unlock()
	return user
}

// Replay returns the user's events after id (at most limit, oldest first),
// looking back over at most the last 5,000 outbox rows.
func (h *Hub) Replay(ctx context.Context, userID string, after int64, limit int) ([]Event, error) {
	var newest int64
	if err := h.DB.QueryRowContext(ctx, `SELECT COALESCE(max(id), 0) FROM outbox`).Scan(&newest); err != nil {
		return nil, err
	}
	from := max(after, newest-5000)
	var out []Event
	for len(out) < limit {
		evs, err := h.after(ctx, from, 500)
		if err != nil {
			return nil, err
		}
		for _, ev := range evs {
			if h.UserOf(ctx, ev) == userID {
				out = append(out, ev)
				if len(out) == limit {
					break
				}
			}
			from = ev.ID
		}
		if len(evs) < 500 {
			break
		}
	}
	return out, nil
}

// Recent returns the user's last n events (oldest first), looking back over
// at most the last 5,000 outbox rows.
func (h *Hub) Recent(ctx context.Context, userID string, n int) ([]Event, error) {
	rows, err := h.DB.QueryContext(ctx, `SELECT id, topic, payload, created_at FROM outbox
		WHERE id > (SELECT COALESCE(max(id), 0) - 5000 FROM outbox) ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	var all []Event
	for rows.Next() {
		var ev Event
		if err := rows.Scan(&ev.ID, &ev.Topic, &ev.Payload, &ev.At); err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, ev)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []Event
	for _, ev := range all {
		if h.UserOf(ctx, ev) == userID {
			out = append(out, ev)
			if len(out) == n {
				break
			}
		}
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

func (h *Hub) log() *slog.Logger {
	if h.Log != nil {
		return h.Log
	}
	return slog.Default()
}
