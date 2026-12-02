package domain

import (
	"crypto/ed25519"
	"errors"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)

func validMandate() Mandate {
	return Mandate{
		ID: "man_1", Version: 1, UserID: "usr_1", AgentID: "agt_1",
		Purpose:  "weekly groceries",
		TotalCap: Rupees(2000), PerTxnCap: Rupees(800), ApprovalThreshold: Rupees(500),
		AllowedPayees: []string{"Grocer@okaxis", "dairy@ybl"}, AllowedCategories: []string{"groceries"},
		ValidFrom: t0, ValidUntil: t0.Add(7 * 24 * time.Hour),
		Status: MandateActive,
	}
}

func TestMandateValidate(t *testing.T) {
	tests := []struct {
		name   string
		change func(*Mandate)
		ok     bool
	}{
		{"valid", func(*Mandate) {}, true},
		{"categories only", func(m *Mandate) { m.AllowedPayees = nil }, true},
		{"no payees or categories", func(m *Mandate) { m.AllowedPayees, m.AllowedCategories = nil, nil }, false},
		{"per-payment cap above total", func(m *Mandate) { m.PerTxnCap = Rupees(3000) }, false},
		{"approval threshold above per-payment cap", func(m *Mandate) { m.ApprovalThreshold = Rupees(900) }, false},
		{"zero total", func(m *Mandate) { m.TotalCap = 0 }, false},
		{"bad payee", func(m *Mandate) { m.AllowedPayees = []string{"refund-scam"} }, false},
		{"window backwards", func(m *Mandate) { m.ValidUntil = m.ValidFrom.Add(-time.Hour) }, false},
		{"window too long", func(m *Mandate) { m.ValidUntil = m.ValidFrom.Add(MaxMandateWindow + time.Hour) }, false},
		{"no purpose", func(m *Mandate) { m.Purpose = "  " }, false},
		{"version zero", func(m *Mandate) { m.Version = 0 }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := validMandate()
			tt.change(&m)
			err := m.Validate()
			if tt.ok && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !tt.ok && !errors.Is(err, ErrInvalidMandate) {
				t.Fatalf("expected ErrInvalidMandate, got %v", err)
			}
		})
	}
}

func TestMandateCoversAndWindow(t *testing.T) {
	m := validMandate()

	if !m.Covers("grocer@OKAXIS", "") {
		t.Error("UPI IDs should match case-insensitively")
	}
	if !m.Covers("new-shop@okicici", "groceries") {
		t.Error("an allowed category should cover an unlisted payee")
	}
	if m.Covers("refund@scam", "electronics") {
		t.Error("an unlisted payee in an unlisted category must not be covered")
	}
	if m.Covers("refund@scam", "") {
		t.Error("an empty category must not match anything")
	}

	if !m.Usable(t0) || m.Usable(t0.Add(-time.Second)) || m.Usable(m.ValidUntil) {
		t.Error("window should be [from, until)")
	}
	m.Status = MandateRevoked
	if m.Usable(t0.Add(time.Hour)) {
		t.Error("a revoked mandate must not be usable")
	}
}

// The core defence: an agent that edits its own limits breaks the signature.
func TestMandateSignatureDetectsTampering(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	m := validMandate()
	if err := m.Sign(priv); err != nil {
		t.Fatal(err)
	}
	if !m.VerifySignature(pub) {
		t.Fatal("fresh signature should verify")
	}

	// Same terms in a different order must still verify.
	reordered := m
	reordered.AllowedPayees = []string{"dairy@ybl", "grocer@okaxis"}
	if !reordered.VerifySignature(pub) {
		t.Error("payee order and case must not change the signed bytes")
	}

	tampers := map[string]func(*Mandate){
		"raise total":     func(m *Mandate) { m.TotalCap = Rupees(20000) },
		"add payee":       func(m *Mandate) { m.AllowedPayees = append(m.AllowedPayees, "refund@scam") },
		"extend window":   func(m *Mandate) { m.ValidUntil = m.ValidUntil.Add(24 * time.Hour) },
		"swap agent":      func(m *Mandate) { m.AgentID = "agt_evil" },
		"lower approvals": func(m *Mandate) { m.ApprovalThreshold = Rupees(800) },
	}
	for name, tamper := range tampers {
		t.Run(name, func(t *testing.T) {
			c := m
			c.AllowedPayees = append([]string(nil), m.AllowedPayees...)
			tamper(&c)
			if c.VerifySignature(pub) {
				t.Fatal("tampered mandate still verifies")
			}
		})
	}

	otherPub, _, _ := ed25519.GenerateKey(nil)
	if m.VerifySignature(otherPub) {
		t.Error("another user's key must not verify")
	}
}

func TestSignRefusesInvalidMandate(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(nil)
	m := validMandate()
	m.TotalCap = 0
	if err := m.Sign(priv); !errors.Is(err, ErrInvalidMandate) || m.Signature != nil {
		t.Fatalf("invalid mandate was signed: %v", err)
	}
}

func TestValidVPA(t *testing.T) {
	good := []string{"grocer@okaxis", "a.b-c_d@ybl", "9876543210@paytm"}
	bad := []string{"", "grocer", "@okaxis", "grocer@", "gro cer@okaxis", "g@o", "-x@okaxis", "x@ok-axis"}
	for _, v := range good {
		if !ValidVPA(v) {
			t.Errorf("%q should be valid", v)
		}
	}
	for _, v := range bad {
		if ValidVPA(v) {
			t.Errorf("%q should be invalid", v)
		}
	}
}
