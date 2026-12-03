package sim

import (
	"fmt"
	"slices"
	"time"
)

// Reserve Pay ("single block, multiple debits"): the payer blocks an amount
// once, and payments made against that block draw it down without touching
// the rest of the balance. Debits beyond the block fail at once.

// MaxBlockPaise caps one block, like the per-payment limit.
const MaxBlockPaise = MaxTxnPaise

// MaxBlockValidity is the longest a block may stay open.
const MaxBlockValidity = 90 * 24 * time.Hour

const (
	CodeMandateNotFound   = "MANDATE_NOT_FOUND"
	CodeMandateInactive   = "MANDATE_INACTIVE"
	CodeMandateExceeded   = "MANDATE_LIMIT_EXCEEDED"
	CodePayeeNotInMandate = "PAYEE_NOT_IN_MANDATE"
	CodeMandatePayer      = "MANDATE_PAYER_MISMATCH"
	CodeInvalidValidity   = "INVALID_VALIDITY"
)

// BlockStatus is the life of a block.
type BlockStatus string

const (
	BlockActive  BlockStatus = "ACTIVE"
	BlockRevoked BlockStatus = "REVOKED"
	BlockExpired BlockStatus = "EXPIRED"
)

// Block is a Reserve Pay mandate as the bank sees it.
type Block struct {
	ID            string      `json:"id"`
	ClientRef     string      `json:"client_ref"`
	PayerVPA      string      `json:"payer_vpa"`
	PayeeVPAs     []string    `json:"payee_vpas"` // empty = any registered payee
	BlockedPaise  int64       `json:"blocked_paise"`
	DebitedPaise  int64       `json:"debited_paise"`
	PendingPaise  int64       `json:"pending_paise"`  // debits started but not settled
	ReleasedPaise int64       `json:"released_paise"` // returned to the balance on revoke or expiry
	Status        BlockStatus `json:"status"`
	ValidUntil    time.Time   `json:"valid_until"`
	CreatedAt     time.Time   `json:"created_at"`
	UpdatedAt     time.Time   `json:"updated_at"`
}

// RemainingPaise is what can still be debited.
func (b *Block) RemainingPaise() int64 {
	if b.Status != BlockActive {
		return 0
	}
	return b.BlockedPaise - b.DebitedPaise - b.PendingPaise
}

// MandateRequest asks the bank to block funds.
type MandateRequest struct {
	ClientRef   string    `json:"client_ref"`
	PayerVPA    string    `json:"payer_vpa"`
	PayeeVPAs   []string  `json:"payee_vpas"`
	AmountPaise int64     `json:"amount_paise"`
	ValidUntil  time.Time `json:"valid_until"`
}

// CreateMandate blocks funds at once: they leave the available balance and
// can only be spent through payments that name this mandate.
func (s *Sim) CreateMandate(r MandateRequest) (Block, bool, error) {
	switch {
	case r.ClientRef == "" || len(r.ClientRef) > 128:
		return Block{}, false, &Error{CodeMissingRef, "client_ref must be 1-128 characters"}
	case !vpaPattern.MatchString(r.PayerVPA):
		return Block{}, false, &Error{CodeInvalidVPA, "payer must be a valid UPI ID"}
	case r.AmountPaise <= 0:
		return Block{}, false, &Error{CodeInvalidAmount, "block amount must be positive"}
	case r.AmountPaise > MaxBlockPaise:
		return Block{}, false, &Error{CodeLimitExceeded, "block is over the ₹1,00,000 limit"}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if id, ok := s.blockByRef[[2]string{r.PayerVPA, r.ClientRef}]; ok {
		b := s.blocks[id]
		s.refreshBlock(b)
		return copyBlock(b), false, nil
	}

	now := s.opts.Now()
	if !r.ValidUntil.After(now) || r.ValidUntil.Sub(now) > MaxBlockValidity {
		return Block{}, false, &Error{CodeInvalidValidity, "valid_until must be in the future and within 90 days"}
	}
	for _, p := range r.PayeeVPAs {
		if _, ok := s.payees[p]; !ok {
			return Block{}, false, &Error{CodeUnknownPayee, p + " is not a registered payee"}
		}
	}
	bal, ok := s.balances[r.PayerVPA]
	if !ok {
		return Block{}, false, &Error{CodeUnknownPayer, r.PayerVPA + " has no account here"}
	}
	if bal < r.AmountPaise {
		return Block{}, false, &Error{CodeInsufficientFunds, "not enough balance to block this amount"}
	}

	s.balances[r.PayerVPA] = bal - r.AmountPaise
	b := &Block{
		ID: newID("mdt"), ClientRef: r.ClientRef, PayerVPA: r.PayerVPA, PayeeVPAs: slices.Clone(r.PayeeVPAs),
		BlockedPaise: r.AmountPaise, Status: BlockActive, ValidUntil: r.ValidUntil, CreatedAt: now, UpdatedAt: now,
	}
	s.blocks[b.ID] = b
	s.blockByRef[[2]string{r.PayerVPA, r.ClientRef}] = b.ID
	return copyBlock(b), true, nil
}

// Mandate returns a block, expiring it first if its time has passed.
func (s *Sim) Mandate(id string) (Block, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.blocks[id]
	if !ok {
		return Block{}, false
	}
	s.refreshBlock(b)
	return copyBlock(b), true
}

// RevokeMandate ends a block and returns the unspent part to the balance.
// Debits already in flight still settle against it.
func (s *Sim) RevokeMandate(id string) (Block, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.blocks[id]
	if !ok {
		return Block{}, &Error{CodeMandateNotFound, "no such mandate"}
	}
	s.refreshBlock(b)
	if b.Status == BlockActive {
		s.release(b, BlockRevoked)
	}
	return copyBlock(b), nil
}

// reserveDebit checks a payment against its block and holds the amount.
// Caller holds s.mu.
func (s *Sim) reserveDebit(mandateID, payer, payee string, amount int64) error {
	b, ok := s.blocks[mandateID]
	if !ok {
		return &Error{CodeMandateNotFound, "no such mandate"}
	}
	s.refreshBlock(b)
	switch {
	case b.Status != BlockActive:
		return &Error{CodeMandateInactive, "mandate is " + string(b.Status)}
	case b.PayerVPA != payer:
		return &Error{CodeMandatePayer, "mandate belongs to another payer"}
	case len(b.PayeeVPAs) > 0 && !slices.Contains(b.PayeeVPAs, payee):
		return &Error{CodePayeeNotInMandate, payee + " is not allowed by this mandate"}
	case amount > b.RemainingPaise():
		return &Error{CodeMandateExceeded, fmt.Sprintf("only %d paise left in this mandate", b.RemainingPaise())}
	}
	b.PendingPaise += amount
	b.UpdatedAt = s.opts.Now()
	return nil
}

// settleDebit turns a held amount into a debit. Caller holds s.mu.
func (s *Sim) settleDebit(mandateID string, amount int64) {
	b := s.blocks[mandateID]
	b.PendingPaise -= amount
	b.DebitedPaise += amount
	b.UpdatedAt = s.opts.Now()
}

// releaseDebit gives a failed debit's hold back to the block. Caller holds s.mu.
func (s *Sim) releaseDebit(mandateID string, amount int64) {
	b := s.blocks[mandateID]
	b.PendingPaise -= amount
	if b.Status != BlockActive {
		// The block already ended: the held money goes back to the balance too.
		s.balances[b.PayerVPA] += amount
		b.ReleasedPaise += amount
	}
	b.UpdatedAt = s.opts.Now()
}

// refreshBlock expires a block whose time has passed. Caller holds s.mu.
func (s *Sim) refreshBlock(b *Block) {
	if b.Status == BlockActive && !s.opts.Now().Before(b.ValidUntil) {
		s.release(b, BlockExpired)
	}
}

// release ends a block and returns what was neither debited nor in flight.
// Caller holds s.mu.
func (s *Sim) release(b *Block, to BlockStatus) {
	free := b.BlockedPaise - b.DebitedPaise - b.PendingPaise
	s.balances[b.PayerVPA] += free
	b.ReleasedPaise += free
	b.Status = to
	b.UpdatedAt = s.opts.Now()
}

func copyBlock(b *Block) Block {
	c := *b
	c.PayeeVPAs = slices.Clone(b.PayeeVPAs)
	return c
}
