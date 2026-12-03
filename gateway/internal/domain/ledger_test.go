package domain

import (
	"encoding/hex"
	"errors"
	"testing"
	"time"
)

func buildChain(n int) []LedgerEntry {
	at := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	var out []LedgerEntry
	var prev *LedgerEntry
	for i := range n {
		e := NextEntry(prev, "int_"+string(rune('a'+i)), EventSettled, []byte(`{"amount_paise":45000}`), at)
		out = append(out, e)
		prev = &out[len(out)-1]
	}
	return out
}

func TestLedgerChainVerifies(t *testing.T) {
	chain := buildChain(5)
	if bad, err := VerifyChain(chain); err != nil || bad != 0 {
		t.Fatalf("intact chain reported broken at %d: %v", bad, err)
	}
	if chain[0].Seq != 1 || chain[4].Seq != 5 || chain[1].PrevHash != chain[0].Hash {
		t.Fatal("rows are not linked")
	}
	if bad, err := VerifyChain(nil); err != nil || bad != 0 {
		t.Fatal("empty chain is trivially intact")
	}
}

func TestLedgerDetectsTampering(t *testing.T) {
	tests := []struct {
		name    string
		tamper  func([]LedgerEntry) []LedgerEntry
		wantSeq int64
	}{
		{"edit an event", func(c []LedgerEntry) []LedgerEntry { c[2].Event = EventReversed; return c }, 3},
		{"edit a payload", func(c []LedgerEntry) []LedgerEntry { c[1].PayloadHash[0] ^= 1; return c }, 2},
		{"edit the intent", func(c []LedgerEntry) []LedgerEntry { c[3].IntentID = "int_other"; return c }, 4},
		{"delete a row", func(c []LedgerEntry) []LedgerEntry { return append(c[:2], c[3:]...) }, 4},
		{"swap two rows", func(c []LedgerEntry) []LedgerEntry { c[1], c[2] = c[2], c[1]; return c }, 3},
		{
			"rewrite a row and its own hash",
			func(c []LedgerEntry) []LedgerEntry {
				c[1].Event = EventReversed
				c[1].Hash = computeHash(c[1].PrevHash, c[1].Seq, c[1].IntentID, c[1].Event, c[1].PayloadHash)
				return c // row 2 is now self-consistent, but row 3 no longer points at it
			},
			3,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			chain := tt.tamper(buildChain(5))
			bad, err := VerifyChain(chain)
			if !errors.Is(err, ErrChainBroken) {
				t.Fatalf("tampering not detected: %v", err)
			}
			if bad != tt.wantSeq {
				t.Fatalf("first broken seq = %d, want %d", bad, tt.wantSeq)
			}
		})
	}
}

// Length prefixes matter: without them, ("ab","c") and ("a","bc") would hash the same.
func TestLedgerFieldsAreUnambiguous(t *testing.T) {
	var zero Hash
	a := computeHash(zero, 1, "int_ab", LedgerEvent("c"), zero)
	b := computeHash(zero, 1, "int_a", LedgerEvent("bc"), zero)
	if a == b {
		t.Fatal("different fields produced the same hash")
	}
}

// The same vector is checked in SQL (db/tests/02_ledger.sql), so the Go
// writer and the database's own verifier can never drift apart.
func TestLedgerHashKnownVector(t *testing.T) {
	at := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	payload := []byte(`{"amount_paise":45000}`)
	first := NextEntry(nil, "int_test", EventSettled, payload, at)
	second := NextEntry(&first, "int_test", EventReversed, payload, at)

	for _, c := range []struct {
		got  Hash
		want string
	}{
		{first.PayloadHash, "822caf6d761342ec7ffb9b75d92dfb44fc82341475e1227db0fa225a914ba5cb"},
		{first.Hash, "bde9a5f668339fdccd6415870a9192a7f86fb60ffec2f0e141bf57467a43b700"},
		{second.Hash, "0462597ff9e7953264f4aa335c70c27cad376753c462b7320bcd1aec4e9f8670"},
	} {
		if hex.EncodeToString(c.got[:]) != c.want {
			t.Errorf("got %x, want %s", c.got, c.want)
		}
	}
}

func TestHashOK(t *testing.T) {
	e := NextEntry(nil, "int_1", EventSettled, []byte(`{"a":1}`), time.Now())
	if !e.HashOK() {
		t.Fatal("fresh row")
	}
	e.Event = EventReversed
	if e.HashOK() {
		t.Fatal("edited row passed")
	}
}
