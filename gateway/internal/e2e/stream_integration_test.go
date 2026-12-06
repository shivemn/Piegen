//go:build integration

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/shivemn/piegen/gateway/internal/store"
	"github.com/shivemn/piegen/gateway/internal/stream"
)

func startHub(t *testing.T, e *env) *stream.Hub {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h := &stream.Hub{DB: e.db, Owners: store.Agents{DB: e.db}}
	go h.Run(ctx)
	time.Sleep(200 * time.Millisecond) // LISTEN in place
	return h
}

// The task's bar: a decision reaches the user's stream within 250 ms.
func TestDecisionsStreamToTheirOwner(t *testing.T) {
	e := setup(t)
	h := startHub(t, e)
	mine, theirs := h.Subscribe("usr_1"), h.Subscribe("usr_2")
	defer h.Unsubscribe(mine)
	defer h.Unsubscribe(theirs)

	_, p := e.pay("dairy@ybl", 12000, "order-1")
	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev := <-mine.C:
			if ev.Topic != "piegen.intent.decided" {
				continue
			}
			got := time.Now()
			var d struct {
				IntentID  string    `json:"intent_id"`
				Verdict   string    `json:"verdict"`
				PayeeVPA  string    `json:"payee_vpa"`
				DecidedAt time.Time `json:"decided_at"`
				LatencyMS float64   `json:"latency_ms"`
			}
			if err := json.Unmarshal(ev.Payload, &d); err != nil {
				t.Fatal(err)
			}
			if d.IntentID != p.ID || d.Verdict != "allow" || d.PayeeVPA != "dairy@ybl" || d.LatencyMS <= 0 {
				t.Fatalf("event %s", ev.Payload)
			}
			if lag := got.Sub(d.DecidedAt); lag > 250*time.Millisecond {
				t.Fatalf("decision reached the stream after %s", lag)
			} else {
				t.Logf("decided -> stream: %s", lag)
			}
			select {
			case ev := <-theirs.C:
				t.Fatalf("another user got %s", ev.Topic)
			case <-time.After(100 * time.Millisecond):
			}
			return
		case <-deadline:
			t.Fatal("no decision on the stream")
		}
	}
}

func TestStreamOverHTTPResumesWhereItLeftOff(t *testing.T) {
	e := setup(t)
	h := startHub(t, e)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.Serve(w, r, "usr_1") }))
	defer srv.Close()

	open := func(last string) (*bufio.Reader, func()) {
		req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
		if last != "" {
			req.Header.Set("Last-Event-ID", last)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.Header.Get("Content-Type") != "text/event-stream" {
			t.Fatalf("content type %q", resp.Header.Get("Content-Type"))
		}
		return bufio.NewReader(resp.Body), func() { resp.Body.Close() }
	}
	// next reads one event's id and name.
	next := func(rd *bufio.Reader) (id, name string) {
		for {
			line, err := rd.ReadString('\n')
			if err != nil {
				t.Fatalf("stream ended: %v", err)
			}
			line = strings.TrimSpace(line)
			switch {
			case strings.HasPrefix(line, "id: "):
				id = strings.TrimPrefix(line, "id: ")
			case strings.HasPrefix(line, "event: "):
				name = strings.TrimPrefix(line, "event: ")
			case line == "" && id != "":
				return id, name
			}
		}
	}

	rd, closeFirst := open("")
	e.pay("dairy@ybl", 12000, "order-1")
	firstID, firstName := next(rd)
	if firstName != "piegen.intent.received" {
		t.Fatalf("first event %s", firstName)
	}
	closeFirst()

	// While disconnected, more happens; reconnecting replays it, in order.
	e.pay("dairy@ybl", 13000, "order-2")
	time.Sleep(300 * time.Millisecond)
	rd2, closeSecond := open(firstID)
	defer closeSecond()
	var names []string
	last := firstID
	for len(names) < 4 {
		id, name := next(rd2)
		if id <= last && len(id) == len(last) {
			t.Fatalf("event %s replayed again after %s", id, last)
		}
		last = id
		names = append(names, name)
	}
	if !strings.Contains(strings.Join(names, ","), "piegen.intent.decided") {
		t.Fatalf("replayed %v", names)
	}
}

func TestStreamStartsWithRecentEvents(t *testing.T) {
	e := setup(t)
	h := startHub(t, e)
	e.pay("dairy@ybl", 12000, "order-1")
	e.pay("dairy@ybl", 13000, "order-2")
	time.Sleep(200 * time.Millisecond)
	evs, err := h.Recent(context.Background(), "usr_1", 3)
	if err != nil || len(evs) != 3 || evs[0].ID >= evs[2].ID {
		t.Fatalf("recent: %v %d", err, len(evs))
	}
	if none, _ := h.Recent(context.Background(), "usr_2", 3); len(none) != 0 {
		t.Fatalf("usr_2 sees %d events", len(none))
	}
}
