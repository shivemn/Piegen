package receipt

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
)

var at = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

// A fixed test key, so the fixture in scripts/testdata stays valid.
func testSigner(t *testing.T) *Signer {
	t.Helper()
	s, err := NewSigner(bytes.Repeat([]byte{42}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func sample() Receipt {
	in := domain.Intent{ID: "int_0123456789abcdef01234567", AgentID: "agt_shopper", MandateID: "man_weekly01",
		PayeeVPA: "dairy@ybl", Amount: 12000, State: domain.StateSettled, RailTxnID: "txn_9f8e7d6c5b4a39281706"}
	d := &domain.Decision{IntentID: in.ID, Verdict: domain.VerdictAllow, PolicyVersion: "90ae510496a7",
		ModelVersion: "rules-v1", RiskScore: 12, DecidedAt: at}
	row := domain.NextEntry(nil, in.ID, domain.EventSettled, []byte(`{"intent_id":"int_0123456789abcdef01234567"}`), at.Add(400*time.Millisecond))
	return Build(in, 1, d, []domain.LedgerEntry{row}, at.Add(time.Second))
}

func TestSignAndVerify(t *testing.T) {
	s := testSigner(t)
	signed, err := s.Sign(sample())
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := json.Marshal(signed)
	r, err := Verify(s.Public(), doc)
	if err != nil {
		t.Fatal(err)
	}
	if r.AmountPaise != 12000 || r.Decision.Verdict != "allow" || len(r.Ledger) != 1 || r.Version != Version {
		t.Fatalf("receipt %+v", r)
	}

	// Formatting doesn't matter: the signature covers the canonical form.
	var pretty bytes.Buffer
	json.Indent(&pretty, doc, "", "    ")
	if _, err := Verify(s.Public(), pretty.Bytes()); err != nil {
		t.Fatalf("pretty-printed: %v", err)
	}
}

func TestTamperingIsCaught(t *testing.T) {
	s := testSigner(t)
	signed, _ := s.Sign(sample())
	doc, _ := json.Marshal(signed)

	edits := map[string]string{
		"amount":  strings.Replace(string(doc), `"amount_paise":12000`, `"amount_paise":1200`, 1),
		"payee":   strings.Replace(string(doc), `dairy@ybl`, `mule@ybl`, 1),
		"verdict": strings.Replace(string(doc), `"verdict":"allow"`, `"verdict":"deny"`, 1),
		"ledger":  strings.Replace(string(doc), `"event":"settled"`, `"event":"reversed"`, 1),
	}
	for name, d := range edits {
		if d == string(doc) {
			t.Fatalf("%s: edit did not apply", name)
		}
		if _, err := Verify(s.Public(), []byte(d)); !errors.Is(err, ErrBadSignature) {
			t.Errorf("%s: %v", name, err)
		}
	}

	other, _ := NewSigner(bytes.Repeat([]byte{7}, 32))
	if _, err := Verify(other.Public(), doc); !errors.Is(err, ErrWrongKey) {
		t.Errorf("other key: %v", err)
	}
}

// A gateway bug that signed a row with a wrong hash is still caught.
func TestBadLedgerRowIsCaughtEvenIfSigned(t *testing.T) {
	s := testSigner(t)
	r := sample()
	r.Ledger[0].Event = "reversed" // hash no longer matches
	signed, _ := s.Sign(r)
	doc, _ := json.Marshal(signed)
	if _, err := Verify(s.Public(), doc); !errors.Is(err, ErrBadLedgerRow) {
		t.Fatalf("err %v", err)
	}
}

func TestLinkedRowsMustChain(t *testing.T) {
	s := testSigner(t)
	in := domain.Intent{ID: "int_1", State: domain.StateReversed}
	a := domain.NextEntry(nil, "int_1", domain.EventSettled, []byte("a"), at)
	b := domain.NextEntry(&a, "int_1", domain.EventReversed, []byte("b"), at)
	good := Build(in, 1, nil, []domain.LedgerEntry{a, b}, at)
	signed, _ := s.Sign(good)
	doc, _ := json.Marshal(signed)
	if _, err := Verify(s.Public(), doc); err != nil {
		t.Fatalf("good chain: %v", err)
	}

	// Seq 2 with a correct hash of its own, but pointing at a different seq 1.
	forged := domain.NextEntry(&domain.LedgerEntry{Seq: 1}, "int_1", domain.EventReversed, []byte("b"), at)
	bad := Build(in, 1, nil, []domain.LedgerEntry{a, forged}, at)
	signed, _ = s.Sign(bad)
	doc, _ = json.Marshal(signed)
	if _, err := Verify(s.Public(), doc); !errors.Is(err, ErrBadLedgerRow) {
		t.Fatalf("broken link: %v", err)
	}
}

func TestCanonical(t *testing.T) {
	got, err := Canonical([]byte(` { "b": [3, {"z": "<&>", "a": "₹"}], "a": 1 } `))
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"a":1,"b":[3,{"a":"₹","z":"<&>"}]}`; string(got) != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if _, err := Canonical([]byte(`{"a": 1.5}`)); err == nil {
		t.Fatal("fractions must be refused")
	}
}

func TestKeySizes(t *testing.T) {
	if _, err := NewSigner(make([]byte, 31)); err == nil {
		t.Fatal("short seed accepted")
	}
	if id := KeyID(ed25519.PublicKey(make([]byte, 32))); !strings.HasPrefix(id, "gw_") || len(id) != 19 {
		t.Fatalf("key id %q", id)
	}
}

var update = flag.Bool("update", false, "rewrite scripts/testdata")

// The fixture is what scripts/verify_receipt.py is checked against; keeping
// it valid here keeps the Go and Python verifiers in agreement.
func TestFixture(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "scripts", "testdata")
	s := testSigner(t)
	if *update {
		signed, _ := s.Sign(sample())
		doc, _ := json.MarshalIndent(signed, "", "  ")
		os.WriteFile(filepath.Join(dir, "receipt.json"), append(doc, '\n'), 0o644)
		os.WriteFile(filepath.Join(dir, "receipt-key.txt"), []byte(base64.StdEncoding.EncodeToString(s.Public())+"\n"), 0o644)
	}
	doc, err := os.ReadFile(filepath.Join(dir, "receipt.json"))
	if err != nil {
		t.Fatal(err)
	}
	key, _ := os.ReadFile(filepath.Join(dir, "receipt-key.txt"))
	pub, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(string(key)))
	if _, err := Verify(pub, doc); err != nil {
		t.Fatal(err)
	}
}
