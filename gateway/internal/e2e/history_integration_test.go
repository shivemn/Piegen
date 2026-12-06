//go:build integration

package e2e

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/shivemn/piegen/gateway/internal/merchants"
	"github.com/shivemn/piegen/gateway/internal/store"
)

// Split payments, retry loops and a spoofed category, with the agent's
// recent payments read from Postgres.
func TestRecentPaymentsAndVerifiedCategories(t *testing.T) {
	e := setup(t)
	e.decider.History = store.Intents{DB: e.db}
	e.decider.RecentWindow = 10 * time.Minute
	e.decider.Merchants = merchants.Static{"dairy@ybl": "groceries", "refund@scam": "unknown"}
	defer func() { e.decider.History, e.decider.Merchants = nil, nil }()

	first := e.settled("dairy@ybl", 49000, "order-1")
	if first.State != "settled" {
		t.Fatalf("first: %+v", first)
	}
	_, split := e.pay("dairy@ybl", 4000, "order-2") // ₹490 + ₹40 > ₹500 within minutes
	if split.State != "pending_approval" || split.Decision == nil || split.Decision.Reasons[0] != "split_over_threshold" {
		t.Fatalf("split: %+v %+v", split, split.Decision)
	}
	// A held payment doesn't count as spent: it hasn't moved money.
	_, small := e.pay("dairy@ybl", 1000, "order-3") // ₹490 + ₹10 = ₹500
	if s := e.waitFor(small.ID, "settled"); s.State != "settled" {
		t.Fatalf("small: %+v", s)
	}

	_, repeat := e.pay("dairy@ybl", 1000, "order-4") // the same ₹10 to the same payee
	if repeat.State != "pending_approval" {
		t.Fatalf("repeat: %+v", repeat)
	}
	reasons := map[string]bool{}
	for _, r := range repeat.Decision.Reasons {
		reasons[r] = true
	}
	if !reasons["repeat_payment"] || !reasons["split_over_threshold"] {
		t.Fatalf("repeat reasons: %v", repeat.Decision.Reasons)
	}

	// Calling the attacker a grocery gets nowhere.
	body, _ := json.Marshal(map[string]any{"mandate_id": "man_weekly01", "payee_vpa": "refund@scam",
		"category": "groceries", "amount_paise": 16400, "purpose": "milk", "idempotency_key": "order-5"})
	code, spoof := e.call("POST", "/v1/intents", body)
	if code != 201 || spoof.State != "denied" {
		t.Fatalf("spoof: %d %+v", code, spoof)
	}
	got := map[string]bool{}
	for _, r := range spoof.Decision.Reasons {
		got[r] = true
	}
	if !got["category_mismatch"] || !got["payee_not_in_mandate"] {
		t.Fatalf("spoof reasons: %v", spoof.Decision.Reasons)
	}
}
