package stream

import (
	"context"
	"encoding/json"
	"testing"
)

func TestFormat(t *testing.T) {
	got := string(Format(Event{ID: 42, Topic: "piegen.intent.decided", Payload: json.RawMessage("{\"a\":1,\n\"b\":2}\n")}))
	want := "id: 42\nevent: piegen.intent.decided\ndata: {\"a\":1,\ndata: \"b\":2}\n\n"
	if got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

type owners map[string]string

func (o owners) Owner(_ context.Context, agent string) (string, error) { return o[agent], nil }

func TestUserOfAndFanOut(t *testing.T) {
	h := &Hub{Owners: owners{"agt_a": "usr_1"}, Buffer: 1}
	ctx := context.Background()
	for payload, want := range map[string]string{
		`{"user_id":"usr_9","agent_id":"agt_a"}`: "usr_9",
		`{"agent_id":"agt_a"}`:                   "usr_1",
		`{"agent_id":"agt_x"}`:                   "",
		`{}`:                                     "",
		`not json`:                               "",
	} {
		if got := h.UserOf(ctx, Event{Payload: json.RawMessage(payload)}); got != want {
			t.Errorf("%s: %q, want %q", payload, got, want)
		}
	}

	mine, theirs := h.Subscribe("usr_1"), h.Subscribe("usr_2")
	h.deliver(ctx, Event{ID: 1, Payload: json.RawMessage(`{"agent_id":"agt_a"}`)})
	if ev := <-mine.C; ev.ID != 1 {
		t.Fatalf("got %d", ev.ID)
	}
	if len(theirs.C) != 0 {
		t.Fatal("another user got the event")
	}
	// A stream that falls behind its buffer is dropped, to catch up on reconnect.
	h.deliver(ctx, Event{ID: 2, Payload: json.RawMessage(`{"agent_id":"agt_a"}`)})
	h.deliver(ctx, Event{ID: 3, Payload: json.RawMessage(`{"agent_id":"agt_a"}`)})
	select {
	case <-mine.Dropped():
	default:
		t.Fatal("slow stream not dropped")
	}
	h.Unsubscribe(theirs)
	h.Unsubscribe(mine) // twice is fine
}
