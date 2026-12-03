package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/intents"
	"github.com/shivemn/piegen/gateway/internal/pipeline"
)

// fakeDecider approves everything, or fails while down is set.
type fakeDecider struct {
	mu        sync.Mutex
	down      bool
	calls     int
	decisions map[string]domain.Decision
}

func (f *fakeDecider) Decide(_ context.Context, rec intents.Record) (pipeline.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.down {
		return pipeline.Result{}, errors.New("redis: connection refused")
	}
	if d, ok := f.decisions[rec.ID]; ok {
		rec.State = d.NextState()
		return pipeline.Result{Record: rec, Decision: d}, nil
	}
	d := domain.Decision{IntentID: rec.ID, Verdict: domain.VerdictRequireApproval,
		Reasons: []domain.Reason{domain.ReasonOverApprovalAmount}, PolicyVersion: "p1", ModelVersion: "none",
		Latency: 420 * time.Microsecond, DecidedAt: now}
	f.decisions[rec.ID] = d
	rec.State = d.NextState()
	return pipeline.Result{Record: rec, Decision: d, Fresh: true, Spans: []pipeline.Span{
		{Name: "policy", Dur: 150 * time.Microsecond}, {Name: "budget", Dur: 1200 * time.Microsecond},
	}}, nil
}

func (f *fakeDecider) Decision(_ context.Context, id string) (domain.Decision, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d, ok := f.decisions[id]; ok {
		return d, nil
	}
	return domain.Decision{}, pipeline.ErrNoDecision
}

func TestIntentGetsItsDecision(t *testing.T) {
	dec := &fakeDecider{decisions: map[string]domain.Decision{}}
	_, agent := setupWith(t, func(d *Deps) { d.Decider = dec })
	pay := map[string]any{"mandate_id": "man_weekly01", "payee_vpa": "dairy@ybl", "category": "groceries",
		"amount_paise": 60000, "purpose": "milk", "idempotency_key": "order-1"}

	rec, out := agent.do(http.MethodPost, "/v1/intents", pay)
	if rec.Code != http.StatusCreated || out["state"] != "pending_approval" {
		t.Fatalf("create: %d %v", rec.Code, out)
	}
	d := out["decision"].(map[string]any)
	if d["verdict"] != "require_approval" || d["latency_us"] != float64(420) || d["reasons"].([]any)[0] != "over_approval_threshold" {
		t.Fatalf("decision: %v", d)
	}
	if got := rec.Header().Get("Server-Timing"); got != "policy;dur=0.150, budget;dur=1.200" {
		t.Fatalf("Server-Timing %q", got)
	}

	// A retry gets the same decision and no timing (nothing ran).
	rec, out = agent.do(http.MethodPost, "/v1/intents", pay)
	if rec.Code != http.StatusOK || out["decision"].(map[string]any)["verdict"] != "require_approval" || rec.Header().Get("Server-Timing") != "" {
		t.Fatalf("retry: %d %v %v", rec.Code, out, rec.Header())
	}

	rec, out = agent.do(http.MethodGet, "/v1/intents/"+out["id"].(string), nil)
	if rec.Code != http.StatusOK || out["decision"] == nil {
		t.Fatalf("get: %d %v", rec.Code, out)
	}
}

func TestUndecidedPaymentCanBeRetried(t *testing.T) {
	dec := &fakeDecider{down: true, decisions: map[string]domain.Decision{}}
	_, agent := setupWith(t, func(d *Deps) { d.Decider = dec })
	pay := map[string]any{"mandate_id": "man_weekly01", "payee_vpa": "dairy@ybl",
		"amount_paise": 12000, "idempotency_key": "order-2"}

	rec, out := agent.do(http.MethodPost, "/v1/intents", pay)
	if rec.Code != http.StatusServiceUnavailable || out["error"] != "decision_unavailable" || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("down: %d %v", rec.Code, out)
	}
	if !strings.HasPrefix(out["intent_id"].(string), "int_") {
		t.Fatalf("intent id: %v", out)
	}

	rec, out = agent.do(http.MethodGet, "/v1/intents/"+out["intent_id"].(string), nil)
	if rec.Code != http.StatusOK || out["state"] != "received" || out["decision"] != nil {
		t.Fatalf("undecided get: %d %v", rec.Code, out)
	}

	dec.mu.Lock()
	dec.down = false
	dec.mu.Unlock()
	rec, out = agent.do(http.MethodPost, "/v1/intents", pay)
	if rec.Code != http.StatusOK || out["state"] != "pending_approval" || dec.calls != 2 {
		t.Fatalf("retry after recovery: %d %v (calls %d)", rec.Code, out, dec.calls)
	}
}
