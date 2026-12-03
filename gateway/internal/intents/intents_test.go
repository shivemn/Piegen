package intents

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
)

var now = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

func setup() (*Service, *MemStore) {
	st := NewMemStore()
	st.Mandates["man_weekly01"] = domain.Mandate{ID: "man_weekly01", Version: 2, AgentID: "agt_shopper", Status: domain.MandateActive}
	st.Mandates["man_theirs01"] = domain.Mandate{ID: "man_theirs01", Version: 1, AgentID: "agt_other", Status: domain.MandateActive}
	return &Service{Store: st, Now: func() time.Time { return now }}, st
}

func milk(key string) Request {
	return Request{MandateID: "man_weekly01", PayeeVPA: "dairy@ybl", Category: "groceries",
		AmountPaise: 12000, Purpose: "milk", IdempotencyKey: key}
}

func TestCreateIntent(t *testing.T) {
	svc, _ := setup()
	rec, created, err := svc.Create(context.Background(), "agt_shopper", milk("k1"))
	if err != nil || !created {
		t.Fatalf("Create = %+v %v %v", rec, created, err)
	}
	if rec.State != domain.StateReceived || rec.MandateVersion != 2 || rec.Amount != 12000 || len(rec.ID) != 28 {
		t.Fatalf("got %+v", rec)
	}
}

// Task 15's done-criterion: 50 parallel retries create one payment.
func TestFiftyParallelRetriesCreateOnePayment(t *testing.T) {
	svc, st := setup()
	var wg sync.WaitGroup
	var mu sync.Mutex
	ids := map[string]bool{}
	creations := 0
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec, created, err := svc.Create(context.Background(), "agt_shopper", milk("retry-me"))
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			ids[rec.ID] = true
			if created {
				creations++
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	if len(ids) != 1 || creations != 1 || st.Count() != 1 {
		t.Fatalf("%d ids, %d creations, %d stored; want 1 each", len(ids), creations, st.Count())
	}
}

func TestReusingAKeyForADifferentPaymentIsRefused(t *testing.T) {
	svc, _ := setup()
	ctx := context.Background()
	if _, _, err := svc.Create(ctx, "agt_shopper", milk("k1")); err != nil {
		t.Fatal(err)
	}
	changes := map[string]func(*Request){
		"amount":  func(r *Request) { r.AmountPaise = 99000 },
		"payee":   func(r *Request) { r.PayeeVPA = "grocer@okaxis" },
		"purpose": func(r *Request) { r.Purpose = "eggs" },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			r := milk("k1")
			change(&r)
			if _, _, err := svc.Create(ctx, "agt_shopper", r); !errors.Is(err, ErrKeyReused) {
				t.Fatalf("err = %v, want ErrKeyReused", err)
			}
		})
	}
}

func TestRetryIsAnsweredEvenAfterTheMandateChanges(t *testing.T) {
	svc, st := setup()
	ctx := context.Background()
	first, _, _ := svc.Create(ctx, "agt_shopper", milk("k1"))
	delete(st.Mandates, "man_weekly01") // revoked or replaced since

	again, created, err := svc.Create(ctx, "agt_shopper", milk("k1"))
	if err != nil || created || again.ID != first.ID {
		t.Fatalf("retry = %+v %v %v", again, created, err)
	}
}

func TestKeysAreScopedPerAgent(t *testing.T) {
	svc, st := setup()
	st.Mandates["man_other01"] = domain.Mandate{ID: "man_other01", Version: 1, AgentID: "agt_other"}
	a, _, _ := svc.Create(context.Background(), "agt_shopper", milk("same"))
	r := milk("same")
	r.MandateID = "man_other01"
	b, created, err := svc.Create(context.Background(), "agt_other", r)
	if err != nil || !created || a.ID == b.ID {
		t.Fatalf("two agents, one key: %v %v %v", a.ID, b.ID, err)
	}
}

func TestCreateRefusals(t *testing.T) {
	svc, _ := setup()
	ctx := context.Background()

	theirs := milk("k1")
	theirs.MandateID = "man_theirs01"
	if _, _, err := svc.Create(ctx, "agt_shopper", theirs); !errors.Is(err, ErrMandateNotFound) {
		t.Errorf("another agent's mandate: %v", err)
	}
	missing := milk("k2")
	missing.MandateID = "man_nope0000"
	if _, _, err := svc.Create(ctx, "agt_shopper", missing); !errors.Is(err, ErrMandateNotFound) {
		t.Errorf("unknown mandate: %v", err)
	}
	for name, change := range map[string]func(*Request){
		"zero amount":   func(r *Request) { r.AmountPaise = 0 },
		"bad payee":     func(r *Request) { r.PayeeVPA = "refund" },
		"no key":        func(r *Request) { r.IdempotencyKey = "" },
		"negative paid": func(r *Request) { r.AmountPaise = -100 },
	} {
		r := milk("k3")
		change(&r)
		if _, _, err := svc.Create(ctx, "agt_shopper", r); !errors.Is(err, domain.ErrInvalidIntent) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestGetOnlyForTheOwningAgent(t *testing.T) {
	svc, _ := setup()
	ctx := context.Background()
	rec, _, _ := svc.Create(ctx, "agt_shopper", milk("k1"))
	if got, err := svc.Get(ctx, "agt_shopper", rec.ID); err != nil || got.ID != rec.ID {
		t.Fatalf("own intent: %v", err)
	}
	if _, err := svc.Get(ctx, "agt_other", rec.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("someone else's intent: %v", err)
	}
}

func TestHashIgnoresOnlyTheKey(t *testing.T) {
	a, b := milk("k1"), milk("k2")
	if a.Hash() != b.Hash() {
		t.Fatal("the key must not be part of the hash")
	}
	b.Category = "dairy"
	if a.Hash() == b.Hash() {
		t.Fatal("every other field must be")
	}
}
