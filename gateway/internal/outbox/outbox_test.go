package outbox

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// memOutbox behaves like the outbox table: claimed rows are locked until the
// batch ends, and published_at only sticks if the batch commits.
type memOutbox struct {
	mu          sync.Mutex
	events      []Event
	published   map[int64]bool
	locked      map[int64]bool
	failCommits int // the next N commits fail (process dies before COMMIT)
}

func newMemOutbox(n int) *memOutbox {
	m := &memOutbox{published: map[int64]bool{}, locked: map[int64]bool{}}
	for i := 1; i <= n; i++ {
		m.events = append(m.events, Event{ID: int64(i), Topic: "piegen.intent.decided", Payload: []byte(fmt.Sprintf(`{"n":%d}`, i))})
	}
	return m
}

func (m *memOutbox) Claim(_ context.Context, limit int) (Batch, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b := &memBatch{m: m}
	for _, e := range m.events {
		if len(b.events) == limit {
			break
		}
		if !m.published[e.ID] && !m.locked[e.ID] { // SKIP LOCKED
			m.locked[e.ID] = true
			b.events = append(b.events, e)
		}
	}
	return b, nil
}

func (m *memOutbox) unpublished() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.events) - len(m.published)
}

type memBatch struct {
	m      *memOutbox
	events []Event
	marked []int64
	ended  bool
}

func (b *memBatch) Events() []Event { return b.events }

func (b *memBatch) MarkPublished(_ context.Context, ids []int64) error {
	b.marked = append(b.marked, ids...)
	return nil
}

func (b *memBatch) Commit() error {
	b.m.mu.Lock()
	defer b.m.mu.Unlock()
	b.release()
	if b.m.failCommits > 0 {
		b.m.failCommits--
		return errors.New("connection lost before COMMIT")
	}
	for _, id := range b.marked {
		b.m.published[id] = true
	}
	return nil
}

func (b *memBatch) Rollback() error {
	b.m.mu.Lock()
	defer b.m.mu.Unlock()
	b.release()
	return nil
}

func (b *memBatch) release() {
	if b.ended {
		return
	}
	b.ended = true
	for _, e := range b.events {
		delete(b.m.locked, e.ID)
	}
}

// broker records every publish and, like JetStream, keeps one copy per msgID.
type broker struct {
	mu        sync.Mutex
	attempts  int
	stream    map[string][]byte
	order     []string
	failAfter int // fail every publish after this many successes; 0 = never
	successes int
}

func newBroker() *broker { return &broker{stream: map[string][]byte{}} }

func (p *broker) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.stream)
}

func (p *broker) Publish(_ context.Context, _, msgID string, data []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.attempts++
	if p.failAfter > 0 && p.successes >= p.failAfter {
		return errors.New("broker unavailable")
	}
	p.successes++
	if _, dup := p.stream[msgID]; !dup {
		p.stream[msgID] = data
		p.order = append(p.order, msgID)
	}
	return nil
}

func TestDrainPublishesEverythingInOrder(t *testing.T) {
	src, pub := newMemOutbox(250), newBroker()
	d := &Drainer{Source: src, Publisher: pub, BatchSize: 100}

	total := 0
	for {
		n, err := d.DrainOnce(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
		total += n
	}
	if total != 250 || len(pub.stream) != 250 || src.unpublished() != 0 {
		t.Fatalf("published %d, stream %d, left %d", total, len(pub.stream), src.unpublished())
	}
	for i, id := range pub.order {
		if id != fmt.Sprintf("outbox-%d", i+1) {
			t.Fatalf("position %d holds %s", i, id)
		}
	}
}

// Task 7's done-criterion: a drainer killed mid-run loses no events.
func TestKilledDrainerLosesNoEvents(t *testing.T) {
	src, pub := newMemOutbox(60), newBroker()

	// First drainer: the broker dies after 25 events, then the process dies
	// before it can commit even those marks.
	pub.failAfter = 25
	src.failCommits = 1
	first := &Drainer{Source: src, Publisher: pub, BatchSize: 40}
	if _, err := first.DrainOnce(context.Background()); err == nil {
		t.Fatal("expected the first drainer to fail")
	}
	if src.unpublished() != 60 {
		t.Fatalf("nothing should be marked after a failed commit; %d unpublished", src.unpublished())
	}

	// A fresh drainer starts on a healthy broker and finishes the job.
	pub.failAfter = 0
	second := &Drainer{Source: src, Publisher: pub, BatchSize: 40}
	for i := 0; src.unpublished() > 0; i++ {
		if _, err := second.DrainOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
		if i > 10 {
			t.Fatal("drainer is not making progress")
		}
	}

	if len(pub.stream) != 60 {
		t.Fatalf("stream holds %d distinct events, want all 60", len(pub.stream))
	}
	if pub.attempts <= 60 {
		t.Fatalf("expected the 25 events from the crashed run to be sent again (attempts %d)", pub.attempts)
	}
}

func TestPartialPublishMarksOnlyWhatWentOut(t *testing.T) {
	src, pub := newMemOutbox(10), newBroker()
	pub.failAfter = 4
	d := &Drainer{Source: src, Publisher: pub, BatchSize: 10}

	n, err := d.DrainOnce(context.Background())
	if err == nil || n != 4 {
		t.Fatalf("n=%d err=%v; want 4 and an error", n, err)
	}
	if src.unpublished() != 6 {
		t.Fatalf("%d unpublished, want 6", src.unpublished())
	}
	if len(src.locked) != 0 {
		t.Fatal("rows must be unlocked after the batch ends")
	}
}

// Two drainers running together never publish the same event twice in one go.
func TestConcurrentDrainersShareTheWork(t *testing.T) {
	src, pub := newMemOutbox(500), newBroker()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d := &Drainer{Source: src, Publisher: pub, BatchSize: 7}
			for src.unpublished() > 0 && ctx.Err() == nil {
				if _, err := d.DrainOnce(ctx); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()

	if len(pub.stream) != 500 || pub.attempts != 500 {
		t.Fatalf("stream %d, attempts %d; want 500 each (no double claims)", len(pub.stream), pub.attempts)
	}
}

func TestRunStopsWithContext(t *testing.T) {
	src, pub := newMemOutbox(3), newBroker()
	wake := make(chan struct{}, 1)
	d := &Drainer{Source: src, Publisher: pub, Interval: time.Hour, Wake: wake}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()

	deadline := time.Now().Add(2 * time.Second)
	for pub.count() < 3 {
		if time.Now().After(deadline) {
			t.Fatal("Run did not drain the backlog")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// New event + a wake-up: drained without waiting for the hour-long tick.
	src.mu.Lock()
	src.events = append(src.events, Event{ID: 4, Topic: "piegen.intent.decided", Payload: []byte(`{}`)})
	src.mu.Unlock()
	wake <- struct{}{}
	for pub.count() < 4 {
		if time.Now().After(deadline) {
			t.Fatal("Wake did not trigger a drain")
		}
		time.Sleep(5 * time.Millisecond)
	}

	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop")
	}
}

func TestInt64Array(t *testing.T) {
	if got := int64Array([]int64{3, 10, 42}); got != "{3,10,42}" {
		t.Fatal(got)
	}
	if got := int64Array(nil); got != "{}" {
		t.Fatal(got)
	}
}
