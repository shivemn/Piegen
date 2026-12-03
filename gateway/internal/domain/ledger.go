package domain

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"time"
)

// LedgerEvent is what a ledger row records.
type LedgerEvent string

const (
	EventDenied   LedgerEvent = "denied"
	EventApproved LedgerEvent = "approved"
	EventSettled  LedgerEvent = "settled"
	EventFailed   LedgerEvent = "failed"
	EventReversed LedgerEvent = "reversed"
)

// Hash is a SHA-256 digest.
type Hash [sha256.Size]byte

// LedgerEntry is one append-only row. Its Hash covers the previous row's
// hash, so editing any old row breaks every row after it.
type LedgerEntry struct {
	Seq         int64
	IntentID    string
	Event       LedgerEvent
	PayloadHash Hash
	PrevHash    Hash
	Hash        Hash
	CreatedAt   time.Time
}

var ErrChainBroken = errors.New("ledger chain broken")

// computeHash = SHA-256(prev || seq || len(intent) || intent || len(event) || event || payload_hash).
// Length prefixes stop two different rows from producing the same bytes.
func computeHash(prev Hash, seq int64, intentID string, ev LedgerEvent, payload Hash) Hash {
	h := sha256.New()
	h.Write(prev[:])
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(seq))
	h.Write(n[:])
	writeField(h, intentID)
	writeField(h, string(ev))
	h.Write(payload[:])
	var out Hash
	copy(out[:], h.Sum(nil))
	return out
}

func writeField(h interface{ Write([]byte) (int, error) }, s string) {
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(s)))
	h.Write(n[:])
	h.Write([]byte(s))
}

// HashOK reports whether the row's hash matches its own fields. It checks
// one row on its own; VerifyChain also checks the links between rows.
func (e LedgerEntry) HashOK() bool {
	return computeHash(e.PrevHash, e.Seq, e.IntentID, e.Event, e.PayloadHash) == e.Hash
}

// NextEntry builds the row that follows prev. Pass nil for the first row.
func NextEntry(prev *LedgerEntry, intentID string, ev LedgerEvent, payload []byte, at time.Time) LedgerEntry {
	e := LedgerEntry{Seq: 1, IntentID: intentID, Event: ev, PayloadHash: sha256.Sum256(payload), CreatedAt: at}
	if prev != nil {
		e.Seq = prev.Seq + 1
		e.PrevHash = prev.Hash
	}
	e.Hash = computeHash(e.PrevHash, e.Seq, e.IntentID, e.Event, e.PayloadHash)
	return e
}

// VerifyChain recomputes every hash and returns the sequence number of the
// first broken row, or 0 and nil when the whole chain is intact.
func VerifyChain(entries []LedgerEntry) (int64, error) {
	var prev Hash
	for i, e := range entries {
		if e.Seq != int64(i+1) {
			return e.Seq, fmt.Errorf("%w: expected seq %d, found %d", ErrChainBroken, i+1, e.Seq)
		}
		if e.PrevHash != prev {
			return e.Seq, fmt.Errorf("%w: seq %d does not point at the row before it", ErrChainBroken, e.Seq)
		}
		if computeHash(e.PrevHash, e.Seq, e.IntentID, e.Event, e.PayloadHash) != e.Hash {
			return e.Seq, fmt.Errorf("%w: seq %d was changed after it was written", ErrChainBroken, e.Seq)
		}
		prev = e.Hash
	}
	return 0, nil
}
