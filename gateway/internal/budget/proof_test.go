package budget

// The concurrency proof: under any interleaving of payments on one mandate,
// spent + held never exceeds the cap, and the books balance afterwards.
//
// rapid generates each case: a cap, a rate limit, and up to 8 agents ("lanes")
// working the same mandate at once, each running its own payments in order the
// way the gateway does (hold, then settle or release, maybe a refund, with
// retries of the same request at any point). The lanes run in parallel while
// a watcher reads the budget over and over. Run it with the race detector:
//
//	go test -race -run Proof -rapid.checks=10000 ./internal/budget/
//
// (make proof does this.) Plain go test runs 100 cases per property.

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
	"pgregory.net/rapid"
)

type opKind int

const (
	opPay     opKind = iota // reserve a new payment
	opSettle                // the rail confirmed one of this lane's held payments
	opRelease               // denied, failed or expired approval: free a hold
	opRefund                // undo a settled payment
	opRetry                 // the agent sends an earlier request again, same key
)

type op struct {
	kind   opKind
	amount int64
	ref    int // which of the lane's earlier payments (settle, release, refund, retry)
}

type payment struct {
	hold   Hold
	amount int64
	state  string // held, refused, settled, late (settled after its hold expired), released, refunded
}

// lane is one agent's payments, run in order.
type lane struct {
	agent    string
	ops      []op
	payments []*payment
}

type plan struct {
	cap   int64
	limit int
	lanes []*lane
}

var caseNo atomic.Int64

func drawPlan(t *rapid.T) plan {
	n := caseNo.Add(1)
	p := plan{
		cap:   rapid.Int64Range(0, 20_000).Draw(t, "cap"),
		limit: rapid.SampledFrom([]int{2, 3, 5, 1000}).Draw(t, "rate_limit"),
	}
	for i := range rapid.IntRange(1, 8).Draw(t, "lanes") {
		l := &lane{agent: fmt.Sprintf("agt_p%d_%d", n, i)}
		pays := 0
		for range rapid.IntRange(1, 10).Draw(t, "ops") {
			k := opPay
			if pays > 0 {
				k = rapid.SampledFrom([]opKind{opPay, opSettle, opSettle, opRelease, opRefund, opRetry}).Draw(t, "kind")
			}
			o := op{kind: k}
			if k == opPay {
				o.amount = rapid.Int64Range(1, 8_000).Draw(t, "amount")
				pays++
			} else {
				o.ref = rapid.IntRange(0, pays-1).Draw(t, "ref")
			}
			l.ops = append(l.ops, o)
		}
		p.lanes = append(p.lanes, l)
	}
	return p
}

// run plays every lane at once against b, with a watcher checking the cap.
// It returns how many times the watcher looked.
func (p plan) run(t *rapid.T, b *Budgets, mandate string, advance func()) int {
	var start, done sync.WaitGroup
	start.Add(1)
	errs := make(chan error, len(p.lanes)+1)
	for li, l := range p.lanes {
		done.Add(1)
		go func() {
			defer done.Done()
			start.Wait()
			for i, o := range l.ops {
				if advance != nil {
					advance()
				}
				if err := l.do(b, mandate, li, i, o, p.cap); err != nil {
					errs <- err
					return
				}
			}
		}()
	}

	stop := make(chan struct{})
	var looks atomic.Int64
	var watcher sync.WaitGroup
	watcher.Add(1)
	go func() {
		defer watcher.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			spent, held, err := b.State(ctx, mandate)
			if err != nil {
				errs <- err
				return
			}
			looks.Add(1)
			if held < 0 || spent < 0 {
				errs <- fmt.Errorf("negative books: spent %d held %d", spent, held)
				return
			}
			if advance == nil && int64(spent+held) > p.cap {
				errs <- fmt.Errorf("watcher saw spent %d + held %d > cap %d", spent, held, p.cap)
				return
			}
		}
	}()

	start.Done()
	done.Wait()
	close(stop)
	watcher.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	return int(looks.Load())
}

func (l *lane) do(b *Budgets, mandate string, li, i int, o op, cap int64) error {
	switch o.kind {
	case opPay:
		p := &payment{amount: o.amount, hold: Hold{
			AgentID: l.agent, IdempotencyKey: fmt.Sprintf("k%d", i), MandateID: mandate,
			IntentID: fmt.Sprintf("int_%s_%d", l.agent, i), Amount: domain.Money(o.amount), Cap: domain.Money(cap),
		}}
		r, err := b.Reserve(ctx, p.hold)
		if err != nil {
			return err
		}
		switch r.Outcome {
		case Held:
			p.state = "held"
		case OverBudget, RateLimited:
			p.state = "refused"
		default:
			return fmt.Errorf("reserve: unexpected %s", r.Outcome)
		}
		if r.Replay {
			return fmt.Errorf("a new payment came back as a replay")
		}
		l.payments = append(l.payments, p)
	case opRetry:
		p := l.payments[o.ref]
		r, err := b.Reserve(ctx, p.hold)
		if err != nil {
			return err
		}
		// A retry must never hold twice. Once answered, the first answer comes
		// back; a request refused by the rate limit may be tried again.
		if p.state != "refused" && (!r.Replay || r.Outcome != Held) {
			return fmt.Errorf("retry of a held payment got %s (replay %v)", r.Outcome, r.Replay)
		}
		if p.state == "refused" && r.Outcome == Held && !r.Replay {
			p.state = "held"
		}
	case opSettle:
		p := l.payments[o.ref]
		if p.state != "held" {
			return nil // the gateway only sends authorised payments to the rail
		}
		out, _, err := b.Settle(ctx, mandate, p.hold.IntentID, domain.Money(p.amount))
		if err != nil {
			return err
		}
		switch out {
		case Settled:
			p.state = "settled"
		case SettledWithoutHold:
			p.state = "late"
		default:
			return fmt.Errorf("settle of a held payment: %s", out)
		}
	case opRelease:
		p := l.payments[o.ref]
		if p.state != "held" {
			return nil
		}
		out, amt, err := b.Release(ctx, mandate, p.hold.IntentID)
		if err != nil {
			return err
		}
		switch {
		case out == Released && int64(amt) == p.amount:
		case out == NoHold: // it had expired already
		default:
			return fmt.Errorf("release: %s %d", out, amt)
		}
		p.state = "released"
	case opRefund:
		p := l.payments[o.ref]
		if p.state != "settled" && p.state != "late" {
			return nil
		}
		out, amt, err := b.Unspend(ctx, mandate, p.hold.IntentID)
		if err != nil {
			return err
		}
		if out != Unspent || int64(amt) != p.amount {
			return fmt.Errorf("refund: %s %d", out, amt)
		}
		p.state = "refunded"
	}
	return nil
}

// books adds up what the lanes did.
func (p plan) books() (spent, held, late int64) {
	for _, l := range p.lanes {
		for _, pay := range l.payments {
			switch pay.state {
			case "held":
				held += pay.amount
			case "settled":
				spent += pay.amount
			case "late":
				spent += pay.amount
				late += pay.amount
			}
		}
	}
	return
}

// TestProofCapHolds: holds never expire here, so the cap is never crossed,
// at any moment, and the books balance exactly.
func TestProofCapHolds(t *testing.T) {
	for name, rdb := range backends(t) {
		t.Run(name, func(t *testing.T) {
			var cases, looks atomic.Int64
			rapid.Check(t, func(rt *rapid.T) {
				p := drawPlan(rt)
				b := New(rdb, Config{RateLimit: p.limit, HoldTTL: time.Hour})
				mandate := fmt.Sprintf("man_proof%d", caseNo.Load())
				looks.Add(int64(p.run(rt, b, mandate, nil)))
				spent, held, err := b.State(ctx, mandate)
				if err != nil {
					rt.Fatal(err)
				}
				wantSpent, wantHeld, _ := p.books()
				if int64(spent) != wantSpent || int64(held) != wantHeld {
					rt.Fatalf("books: spent %d held %d, want %d and %d", spent, held, wantSpent, wantHeld)
				}
				if int64(spent+held) > p.cap {
					rt.Fatalf("spent %d + held %d > cap %d", spent, held, p.cap)
				}
				cases.Add(1)
			})
			t.Logf("%d interleavings, the cap checked %d times while they ran", cases.Load(), looks.Load())
		})
	}
}

// TestProofExpiredHolds: the clock moves while payments run, so some holds
// expire before the rail answers. The rail has already moved that money, so
// it's counted, and it's the only way past the cap: spent + held never goes
// over by more than what settled after its hold expired, and each such
// settlement is reported as settled_without_hold.
func TestProofExpiredHolds(t *testing.T) {
	for name, rdb := range backends(t) {
		t.Run(name, func(t *testing.T) {
			rapid.Check(t, func(rt *rapid.T) {
				p := drawPlan(rt)
				c := newClock()
				step := rapid.Int64Range(0, 400).Draw(rt, "clock_step_ms")
				b := New(rdb, Config{RateLimit: p.limit, HoldTTL: time.Second})
				b.Now = c.now
				mandate := fmt.Sprintf("man_proof%d", caseNo.Load())
				p.run(rt, b, mandate, func() { c.add(time.Duration(step) * time.Millisecond) })
				spent, held, err := b.State(ctx, mandate)
				if err != nil {
					rt.Fatal(err)
				}
				wantSpent, _, late := p.books()
				if int64(spent) != wantSpent {
					rt.Fatalf("spent %d, want %d", spent, wantSpent)
				}
				if int64(spent+held) > p.cap+late {
					rt.Fatalf("spent %d + held %d > cap %d + late %d", spent, held, p.cap, late)
				}
			})
		})
	}
}
