package stream

import (
	"bytes"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// Serve streams the user's events as Server-Sent Events: first any the
// client missed (after Last-Event-ID, or ?after=), or on a first connection
// the last ?recent=N (at most 200), then live ones, with a comment every
// 15 s so proxies keep the connection open.
func (h *Hub) Serve(w http.ResponseWriter, r *http.Request, userID string) {
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{}) // the server's read timeout would end the stream
	after, _ := strconv.ParseInt(r.Header.Get("Last-Event-ID"), 10, 64)
	if q := r.URL.Query().Get("after"); q != "" && after == 0 {
		after, _ = strconv.ParseInt(q, 10, 64)
	}

	sub := h.Subscribe(userID) // before the replay, so nothing falls in between
	defer h.Unsubscribe(sub)

	hdr := w.Header()
	hdr.Set("Content-Type", "text/event-stream")
	hdr.Set("Cache-Control", "no-cache, no-store")
	hdr.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	write := func(b []byte) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(20 * time.Second))
		if _, err := w.Write(b); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	if !write([]byte("retry: 2000\n: ready\n\n")) {
		return
	}

	sent := after
	send := func(ev Event) bool {
		if ev.ID <= sent {
			return true // already sent by the replay
		}
		sent = ev.ID
		return write(Format(ev))
	}
	if n, _ := strconv.Atoi(r.URL.Query().Get("recent")); after == 0 && n > 0 {
		recent, err := h.Recent(r.Context(), userID, min(n, 200))
		if err != nil {
			h.log().Warn("stream: recent events failed", "user", userID, "err", err)
		}
		for _, ev := range recent {
			if !send(ev) {
				return
			}
		}
	}
	if after > 0 {
		missed, err := h.Replay(r.Context(), userID, after, 1000)
		if err != nil {
			h.log().Warn("stream: replay failed", "user", userID, "err", err)
		}
		for _, ev := range missed {
			if !send(ev) {
				return
			}
		}
	}

	keep := time.NewTicker(15 * time.Second)
	defer keep.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-sub.Dropped():
			return // fell behind; the client reconnects and replays
		case ev := <-sub.C:
			if !send(ev) {
				return
			}
		case <-keep.C:
			if !write([]byte(": keep-alive\n\n")) {
				return
			}
		}
	}
}

// Format writes one event in the SSE wire format.
func Format(ev Event) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "id: %d\nevent: %s\n", ev.ID, ev.Topic)
	for _, line := range bytes.Split(bytes.TrimSpace(ev.Payload), []byte("\n")) {
		b.WriteString("data: ")
		b.Write(line)
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	return b.Bytes()
}
