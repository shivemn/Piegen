package merchants

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/shivemn/piegen/gateway/internal/rail"
)

type source struct {
	list  []rail.Payee
	err   error
	calls int
}

func (s *source) Payees(context.Context) ([]rail.Payee, error) {
	s.calls++
	return s.list, s.err
}

func TestDirectory(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	src := &source{list: []rail.Payee{{VPA: "grocer@okaxis", Category: "groceries"}, {VPA: "refund@scam", Category: "unknown"}}}
	d := &Directory{Source: src, Now: func() time.Time { return now }}

	if c, ok, err := d.Category(ctx, "GROCER@okaxis"); c != "groceries" || !ok || err != nil {
		t.Fatalf("grocer: %q %v %v", c, ok, err)
	}
	if c, ok, _ := d.Category(ctx, "refund@scam"); c != "unknown" || !ok {
		t.Fatalf("attacker: %q %v", c, ok)
	}
	if src.calls != 1 {
		t.Fatalf("%d list calls, want 1 (cached)", src.calls)
	}

	// An unknown payee refreshes the list, but at most every 30 s.
	if _, ok, _ := d.Category(ctx, "new@shop"); ok || src.calls != 1 {
		t.Fatalf("miss right after a fetch: ok=%v calls=%d", ok, src.calls)
	}
	src.list = append(src.list, rail.Payee{VPA: "new@shop", Category: "groceries"})
	now = now.Add(31 * time.Second)
	if c, ok, _ := d.Category(ctx, "new@shop"); c != "groceries" || !ok || src.calls != 2 {
		t.Fatalf("new merchant: %q %v calls=%d", c, ok, src.calls)
	}

	// The rail going down keeps the last list; with no list, it's an error.
	src.err = errors.New("down")
	now = now.Add(10 * time.Minute)
	if c, ok, err := d.Category(ctx, "grocer@okaxis"); c != "groceries" || !ok || err != nil {
		t.Fatalf("stale list: %q %v %v", c, ok, err)
	}
	fresh := &Directory{Source: src}
	if _, ok, err := fresh.Category(ctx, "grocer@okaxis"); ok || err == nil {
		t.Fatalf("no list: ok=%v err=%v", ok, err)
	}

	if c, ok, _ := (Static{"dairy@ybl": "groceries"}).Category(ctx, "DAIRY@ybl"); c != "groceries" || !ok {
		t.Fatal("static")
	}
}
