package domain

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// MaxMandateWindow is the longest a mandate may stay valid.
const MaxMandateWindow = 90 * 24 * time.Hour

// MandateStatus is the lifecycle of a mandate.
type MandateStatus string

const (
	MandateActive     MandateStatus = "active"
	MandateRevoked    MandateStatus = "revoked"
	MandateExhausted  MandateStatus = "exhausted"
	MandateSuperseded MandateStatus = "superseded" // a newer signed version replaced it
)

var ErrInvalidMandate = errors.New("invalid mandate")

// vpaPattern is a practical check for a UPI ID: handle@psp.
var vpaPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{1,255}@[a-zA-Z][a-zA-Z0-9]{1,63}$`)

// ValidVPA reports whether s looks like a UPI ID (for example grocer@okaxis).
func ValidVPA(s string) bool { return vpaPattern.MatchString(s) }

// Mandate is what a user authorised an agent to spend. Once signed, its
// terms never change; a change creates a new version with a new signature.
type Mandate struct {
	ID                string
	Version           int
	UserID            string
	AgentID           string
	Purpose           string
	TotalCap          Money
	PerTxnCap         Money
	ApprovalThreshold Money // payments above this need a human
	AllowedPayees     []string
	AllowedCategories []string
	ValidFrom         time.Time
	ValidUntil        time.Time
	Signature         []byte
	Status            MandateStatus
}

// Validate checks the terms make sense before the user signs them.
func (m Mandate) Validate() error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	if m.ID == "" || m.UserID == "" || m.AgentID == "" {
		add("id, user and agent are required")
	}
	if m.Version < 1 {
		add("version must start at 1")
	}
	if strings.TrimSpace(m.Purpose) == "" {
		add("purpose is required")
	}
	if m.TotalCap <= 0 {
		add("total cap must be positive")
	}
	if m.PerTxnCap <= 0 || m.PerTxnCap > m.TotalCap {
		add("per-payment cap must be positive and at most the total cap")
	}
	if m.ApprovalThreshold <= 0 || m.ApprovalThreshold > m.PerTxnCap {
		add("approval threshold must be positive and at most the per-payment cap")
	}
	if len(m.AllowedPayees) == 0 && len(m.AllowedCategories) == 0 {
		add("at least one payee or category is required")
	}
	for _, p := range m.AllowedPayees {
		if !ValidVPA(p) {
			add("payee %q is not a valid UPI ID", p)
		}
	}
	if !m.ValidUntil.After(m.ValidFrom) {
		add("valid-until must be after valid-from")
	} else if m.ValidUntil.Sub(m.ValidFrom) > MaxMandateWindow {
		add("mandate window is longer than %v", MaxMandateWindow)
	}

	if len(errs) > 0 {
		return fmt.Errorf("%w: %w", ErrInvalidMandate, errors.Join(errs...))
	}
	return nil
}

// InWindow reports whether at falls inside [ValidFrom, ValidUntil).
func (m Mandate) InWindow(at time.Time) bool {
	return !at.Before(m.ValidFrom) && at.Before(m.ValidUntil)
}

// Usable reports whether payments may be made against the mandate at this time.
func (m Mandate) Usable(at time.Time) bool { return m.Status == MandateActive && m.InWindow(at) }

// Covers reports whether a payee, or its category, is allowed by the mandate.
// Payees compare case-insensitively, as UPI IDs do.
func (m Mandate) Covers(payeeVPA, category string) bool {
	for _, p := range m.AllowedPayees {
		if strings.EqualFold(p, payeeVPA) {
			return true
		}
	}
	return category != "" && slices.Contains(m.AllowedCategories, category)
}

// SigningBytes is the exact byte string the user signs. Lists are sorted and
// payees lowercased, so the same terms always produce the same bytes.
func (m Mandate) SigningBytes() []byte {
	payees := make([]string, len(m.AllowedPayees))
	for i, p := range m.AllowedPayees {
		payees[i] = strings.ToLower(p)
	}
	slices.Sort(payees)
	cats := slices.Clone(m.AllowedCategories)
	slices.Sort(cats)

	b, _ := json.Marshal(struct {
		Kind      string   `json:"kind"`
		ID        string   `json:"id"`
		Version   int      `json:"version"`
		User      string   `json:"user"`
		Agent     string   `json:"agent"`
		Purpose   string   `json:"purpose"`
		Total     int64    `json:"total_paise"`
		PerTxn    int64    `json:"per_txn_paise"`
		Approval  int64    `json:"approval_paise"`
		Payees    []string `json:"payees"`
		Cats      []string `json:"categories"`
		FromUnix  int64    `json:"valid_from"`
		UntilUnix int64    `json:"valid_until"`
	}{"piegen.mandate.v1", m.ID, m.Version, m.UserID, m.AgentID, m.Purpose,
		int64(m.TotalCap), int64(m.PerTxnCap), int64(m.ApprovalThreshold),
		payees, cats, m.ValidFrom.Unix(), m.ValidUntil.Unix()})
	return b
}

// Sign validates the mandate and signs its terms with the user's key.
func (m *Mandate) Sign(userKey ed25519.PrivateKey) error {
	if err := m.Validate(); err != nil {
		return err
	}
	m.Signature = ed25519.Sign(userKey, m.SigningBytes())
	return nil
}

// VerifySignature reports whether the terms are exactly what the user signed.
func (m Mandate) VerifySignature(userKey ed25519.PublicKey) bool {
	return len(userKey) == ed25519.PublicKeySize && len(m.Signature) == ed25519.SignatureSize &&
		ed25519.Verify(userKey, m.SigningBytes(), m.Signature)
}
