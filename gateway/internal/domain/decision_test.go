package domain

import (
	"crypto/ed25519"
	"errors"
	"testing"
	"time"
)

func TestStrictest(t *testing.T) {
	tests := []struct {
		in   []Verdict
		want Verdict
	}{
		{nil, VerdictDeny},
		{[]Verdict{VerdictAllow}, VerdictAllow},
		{[]Verdict{VerdictAllow, VerdictRequireApproval}, VerdictRequireApproval},
		{[]Verdict{VerdictRequireApproval, VerdictAllow, VerdictDeny}, VerdictDeny},
		{[]Verdict{VerdictAllow, "maybe"}, VerdictDeny},
	}
	for _, tt := range tests {
		if got := Strictest(tt.in...); got != tt.want {
			t.Errorf("Strictest(%v) = %s, want %s", tt.in, got, tt.want)
		}
	}
}

func TestDecisionValidateAndNextState(t *testing.T) {
	tests := []struct {
		d     Decision
		ok    bool
		state State
	}{
		{Decision{Verdict: VerdictAllow}, true, StateAuthorised},
		{Decision{Verdict: VerdictRequireApproval, Reasons: []Reason{ReasonOverApprovalAmount}}, true, StatePendingApproval},
		{Decision{Verdict: VerdictDeny, Reasons: []Reason{ReasonPayeeNotInMandate}}, true, StateDenied},
		{Decision{Verdict: VerdictDeny}, false, StateDenied},
		{Decision{Verdict: VerdictAllow, RiskScore: 101}, false, StateAuthorised},
		{Decision{Verdict: "yes"}, false, StateDenied},
	}
	for _, tt := range tests {
		err := tt.d.Validate()
		if tt.ok != (err == nil) {
			t.Errorf("%+v: Validate() = %v", tt.d, err)
		}
		if !tt.ok && !errors.Is(err, ErrInvalidDecision) {
			t.Errorf("%+v: error should wrap ErrInvalidDecision", tt.d)
		}
		if got := tt.d.NextState(); got != tt.state {
			t.Errorf("%+v: NextState() = %s, want %s", tt.d, got, tt.state)
		}
		if !StateReceived.CanMoveTo(tt.d.NextState()) {
			t.Errorf("a decision must always lead to a state reachable from received")
		}
	}
}

func TestAgentStatus(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	a := Agent{ID: "agt_1", PublicKey: pub, Status: AgentActive}
	if !a.CanTransact() {
		t.Fatal("active agent should transact")
	}
	if !a.Verify([]byte("hi"), ed25519.Sign(priv, []byte("hi"))) {
		t.Fatal("own signature should verify")
	}
	if err := a.SetStatus(AgentSuspended); err != nil || a.CanTransact() {
		t.Fatalf("suspend: %v", err)
	}
	if err := a.SetStatus(AgentActive); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if err := a.SetStatus(AgentRevoked); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if err := a.SetStatus(AgentActive); !errors.Is(err, ErrIllegalTransition) {
		t.Fatal("a revoked agent must never come back")
	}
}

func TestReversalCanUndo(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	p := ReversalPlan{Kind: ReversalRefund, Status: ReversalPlanned, ReversibleUntil: now.Add(time.Hour)}
	if !p.CanUndo(now) {
		t.Error("planned refund within its window should be undoable")
	}
	if p.CanUndo(now.Add(time.Hour)) {
		t.Error("window end is exclusive")
	}
	p.Status = ReversalFailed
	if !p.CanUndo(now) {
		t.Error("a failed reversal can be retried")
	}
	p.Status = ReversalDone
	if p.CanUndo(now) {
		t.Error("a done reversal must not run twice")
	}
	p = ReversalPlan{Kind: ReversalNone, Status: ReversalPlanned, ReversibleUntil: now.Add(time.Hour)}
	if p.CanUndo(now) {
		t.Error("an irreversible action cannot be undone")
	}
}
