// Package receipt issues and checks signed payment receipts.
//
// A receipt is a JSON document: the payment, its decision and its ledger
// rows, signed by the gateway's Ed25519 key. Anyone with the public key can
// check it offline, without trusting or even reaching the gateway:
//
//	{"receipt": {...}, "key_id": "gw_...", "signature": "<base64>"}
//
// The signature covers the canonical form of "receipt": object keys sorted,
// no whitespace, integers only, UTF-8 left unescaped. That is what Python's
// json.dumps(r, sort_keys=True, separators=(",", ":"), ensure_ascii=False)
// produces too, so scripts/verify_receipt.py checks the same bytes.
package receipt

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
)

// Version names the receipt format.
const Version = "piegen.receipt.v1"

// Receipt is what the gateway attests to.
type Receipt struct {
	Version        string      `json:"version"`
	IntentID       string      `json:"intent_id"`
	AgentID        string      `json:"agent_id"`
	MandateID      string      `json:"mandate_id"`
	MandateVersion int         `json:"mandate_version"`
	PayeeVPA       string      `json:"payee_vpa"`
	AmountPaise    int64       `json:"amount_paise"`
	State          string      `json:"state"`
	RailTxnID      string      `json:"rail_txn_id"`
	Decision       *Decision   `json:"decision"`
	Ledger         []LedgerRow `json:"ledger"`
	IssuedAt       string      `json:"issued_at"` // RFC 3339, UTC
}

// Decision is the decision part of a receipt.
type Decision struct {
	Verdict       string   `json:"verdict"`
	Reasons       []string `json:"reasons"`
	RiskScore     int      `json:"risk_score"`
	PolicyVersion string   `json:"policy_version"`
	ModelVersion  string   `json:"model_version"`
	DecidedAt     string   `json:"decided_at"`
}

// LedgerRow is one ledger row, hashes in hex. Its hash can be recomputed
// from the other fields (see docs/design.md, "Receipts and the ledger").
type LedgerRow struct {
	Seq         int64  `json:"seq"`
	Event       string `json:"event"`
	PayloadHash string `json:"payload_hash"`
	PrevHash    string `json:"prev_hash"`
	Hash        string `json:"hash"`
	CreatedAt   string `json:"created_at"`
}

// Signed is a receipt with its signature.
type Signed struct {
	Receipt   json.RawMessage `json:"receipt"`
	KeyID     string          `json:"key_id"`
	Signature string          `json:"signature"`
}

// KeyID names a public key: "gw_" and the first 16 hex characters of its SHA-256.
func KeyID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return "gw_" + hex.EncodeToString(sum[:8])
}

// Signer holds the gateway's receipt key.
type Signer struct{ key ed25519.PrivateKey }

// NewSigner takes the 32-byte seed (what piegen-keygen prints as private_seed).
func NewSigner(seed []byte) (*Signer, error) {
	if len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("receipt: key seed must be %d bytes, got %d", ed25519.SeedSize, len(seed))
	}
	return &Signer{key: ed25519.NewKeyFromSeed(seed)}, nil
}

// Public returns the verification key.
func (s *Signer) Public() ed25519.PublicKey { return s.key.Public().(ed25519.PublicKey) }

// KeyID names the verification key.
func (s *Signer) KeyID() string { return KeyID(s.Public()) }

// Sign issues a signed receipt.
func (s *Signer) Sign(r Receipt) (Signed, error) {
	raw, err := json.Marshal(r)
	if err != nil {
		return Signed{}, err
	}
	canon, err := Canonical(raw)
	if err != nil {
		return Signed{}, err
	}
	return Signed{
		Receipt: canon, KeyID: s.KeyID(),
		Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(s.key, canon)),
	}, nil
}

// Build assembles a receipt from a payment, its decision (nil if not yet
// decided) and its ledger rows.
func Build(in domain.Intent, mandateVersion int, d *domain.Decision, rows []domain.LedgerEntry, at time.Time) Receipt {
	r := Receipt{
		Version: Version, IntentID: in.ID, AgentID: in.AgentID, MandateID: in.MandateID, MandateVersion: mandateVersion,
		PayeeVPA: in.PayeeVPA, AmountPaise: int64(in.Amount), State: string(in.State), RailTxnID: in.RailTxnID,
		Ledger: []LedgerRow{}, IssuedAt: stamp(at),
	}
	if d != nil {
		reasons := make([]string, 0, len(d.Reasons))
		for _, x := range d.Reasons {
			reasons = append(reasons, string(x))
		}
		r.Decision = &Decision{Verdict: string(d.Verdict), Reasons: reasons, RiskScore: d.RiskScore,
			PolicyVersion: d.PolicyVersion, ModelVersion: d.ModelVersion, DecidedAt: stamp(d.DecidedAt)}
	}
	for _, e := range rows {
		r.Ledger = append(r.Ledger, LedgerRow{Seq: e.Seq, Event: string(e.Event),
			PayloadHash: hex.EncodeToString(e.PayloadHash[:]), PrevHash: hex.EncodeToString(e.PrevHash[:]),
			Hash: hex.EncodeToString(e.Hash[:]), CreatedAt: stamp(e.CreatedAt)})
	}
	return r
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

var (
	ErrWrongKey     = errors.New("receipt: signed with a different key")
	ErrBadSignature = errors.New("receipt: signature does not match")
	ErrBadLedgerRow = errors.New("receipt: a ledger row's hash does not match its fields")
)

// Verify checks a signed receipt against the gateway's public key and
// recomputes every ledger row's hash. It returns the receipt if all pass.
func Verify(pub ed25519.PublicKey, doc []byte) (Receipt, error) {
	var s Signed
	if err := json.Unmarshal(doc, &s); err != nil {
		return Receipt{}, fmt.Errorf("receipt: not a signed receipt: %w", err)
	}
	if s.KeyID != KeyID(pub) {
		return Receipt{}, fmt.Errorf("%w: receipt names %s, key is %s", ErrWrongKey, s.KeyID, KeyID(pub))
	}
	canon, err := Canonical(s.Receipt)
	if err != nil {
		return Receipt{}, err
	}
	sig, err := base64.StdEncoding.DecodeString(s.Signature)
	if err != nil || !ed25519.Verify(pub, canon, sig) {
		return Receipt{}, ErrBadSignature
	}
	var r Receipt
	if err := json.Unmarshal(canon, &r); err != nil {
		return Receipt{}, err
	}
	for i, row := range r.Ledger {
		e, err := row.entry(r.IntentID)
		if err != nil || !e.HashOK() {
			return Receipt{}, fmt.Errorf("%w: seq %d", ErrBadLedgerRow, row.Seq)
		}
		if i > 0 && row.Seq == r.Ledger[i-1].Seq+1 && row.PrevHash != r.Ledger[i-1].Hash {
			return Receipt{}, fmt.Errorf("%w: seq %d does not follow seq %d", ErrBadLedgerRow, row.Seq, row.Seq-1)
		}
	}
	return r, nil
}

func (l LedgerRow) entry(intentID string) (domain.LedgerEntry, error) {
	e := domain.LedgerEntry{Seq: l.Seq, IntentID: intentID, Event: domain.LedgerEvent(l.Event)}
	for _, f := range []struct {
		dst *domain.Hash
		src string
	}{{&e.PayloadHash, l.PayloadHash}, {&e.PrevHash, l.PrevHash}, {&e.Hash, l.Hash}} {
		b, err := hex.DecodeString(f.src)
		if err != nil || len(b) != len(f.dst) {
			return domain.LedgerEntry{}, errors.New("bad hex")
		}
		copy(f.dst[:], b)
	}
	return e, nil
}

// Canonical re-encodes JSON with sorted keys and no whitespace. It refuses
// fractional numbers, which receipts never contain and canonical forms
// disagree about.
func Canonical(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("receipt: %w", err)
	}
	if err := integersOnly(v); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil { // maps encode with sorted keys
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func integersOnly(v any) error {
	switch x := v.(type) {
	case json.Number:
		if _, err := x.Int64(); err != nil {
			return fmt.Errorf("receipt: number %s is not an integer", x)
		}
	case []any:
		for _, e := range x {
			if err := integersOnly(e); err != nil {
				return err
			}
		}
	case map[string]any:
		for _, e := range x {
			if err := integersOnly(e); err != nil {
				return err
			}
		}
	}
	return nil
}
