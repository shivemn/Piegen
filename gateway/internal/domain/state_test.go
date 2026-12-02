package domain

import (
	"errors"
	"testing"
	"time"
)

// allowed is written out by hand from the design doc's state diagram, so the
// test does not just re-read the map it is checking.
var allowed = map[[2]State]bool{
	{StateReceived, StateAuthorised}:        true,
	{StateReceived, StatePendingApproval}:   true,
	{StateReceived, StateDenied}:            true,
	{StatePendingApproval, StateAuthorised}: true,
	{StatePendingApproval, StateDenied}:     true,
	{StatePendingApproval, StateExpired}:    true,
	{StateAuthorised, StateSubmitted}:       true,
	{StateSubmitted, StateSettled}:          true,
	{StateSubmitted, StateFailed}:           true,
	{StateSubmitted, StatePendingCheck}:     true,
	{StatePendingCheck, StateSettled}:       true,
	{StatePendingCheck, StateFailed}:        true,
	{StateSettled, StateReversed}:           true,
}

// Every one of the 10 x 10 pairs: 13 must pass, the other 87 must fail.
func TestEveryTransitionPair(t *testing.T) {
	if len(AllStates) != 10 {
		t.Fatalf("expected 10 states, got %d; update the diagram and this test together", len(AllStates))
	}
	passed := 0
	for _, from := range AllStates {
		for _, to := range AllStates {
			want := allowed[[2]State{from, to}]
			err := checkTransition(from, to)
			if want && err != nil {
				t.Errorf("%s -> %s should be allowed, got %v", from, to, err)
			}
			if !want && !errors.Is(err, ErrIllegalTransition) {
				t.Errorf("%s -> %s should be rejected", from, to)
			}
			if err == nil {
				passed++
			}
		}
	}
	if passed != len(allowed) {
		t.Errorf("%d transitions allowed, want %d", passed, len(allowed))
	}
}

func TestFinalStates(t *testing.T) {
	final := map[State]bool{StateDenied: true, StateExpired: true, StateFailed: true, StateReversed: true}
	for _, s := range AllStates {
		if s.Final() != final[s] {
			t.Errorf("%s.Final() = %v, want %v", s, s.Final(), final[s])
		}
	}
	if State("made_up").Final() {
		t.Error("an unknown state must not count as final")
	}
}

func TestIntentHappyPathAndReversal(t *testing.T) {
	t0 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	in, err := NewIntent("int_1", "agt_1", "man_1", "k1", "grocer@okaxis", "groceries", "weekly shop", Rupees(450), t0)
	if err != nil {
		t.Fatal(err)
	}
	path := []State{StateAuthorised, StateSubmitted, StatePendingCheck, StateSettled, StateReversed}
	for i, s := range path {
		if err := in.MoveTo(s, t0.Add(time.Duration(i+1)*time.Second)); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
	}
	if in.State != StateReversed || !in.UpdatedAt.Equal(t0.Add(5*time.Second)) {
		t.Fatalf("got state %s at %v", in.State, in.UpdatedAt)
	}
	if err := in.MoveTo(StateSettled, t0); !errors.Is(err, ErrIllegalTransition) {
		t.Fatalf("a reversed payment must not settle again, got %v", err)
	}
}

func TestNewIntentRejectsBadInput(t *testing.T) {
	t0 := time.Now()
	long := make([]byte, MaxIdempotencyKeyLen+1)
	for i := range long {
		long[i] = 'k'
	}
	tests := []struct {
		name   string
		payee  string
		key    string
		amount Money
	}{
		{"zero amount", "a@okaxis", "k", 0},
		{"negative amount", "a@okaxis", "k", -100},
		{"bad payee", "not-a-vpa", "k", 100},
		{"empty key", "a@okaxis", "", 100},
		{"key too long", "a@okaxis", string(long), 100},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewIntent("i", "a", "m", tt.key, tt.payee, "", "", tt.amount, t0)
			if !errors.Is(err, ErrInvalidIntent) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestMoneyHeld(t *testing.T) {
	held := map[State]bool{StateAuthorised: true, StatePendingApproval: true, StateSubmitted: true, StatePendingCheck: true}
	for _, s := range AllStates {
		if s.MoneyHeld() != held[s] {
			t.Errorf("%s.MoneyHeld() = %v", s, s.MoneyHeld())
		}
	}
}
