package sim

import (
	"fmt"
	"regexp"
	"sort"
	"time"
)

// Fault makes payments to one payee misbehave, so the gateway's retries,
// timeouts, deduplication and reconciliation can be tested against a rail
// that fails the way real ones do.
type Fault struct {
	// SettleDelayMS keeps payments PENDING this much longer than usual.
	SettleDelayMS int `json:"settle_delay_ms,omitempty"`
	// ResponseDelayMS holds the HTTP answer to POST /pay this long. The
	// payment is created first, so a client that times out has still paid:
	// the classic "did it go through?" case.
	ResponseDelayMS int `json:"response_delay_ms,omitempty"`
	// DuplicateWebhooks sends every webhook for this payee twice, with the
	// same event ID.
	DuplicateWebhooks bool `json:"duplicate_webhooks,omitempty"`
	// FailWith makes payments FAIL at settlement with this code (for example
	// BANK_DECLINED), after any settle delay: a late failure.
	FailWith string `json:"fail_with,omitempty"`
	// RefundFailWith makes refunds of this payee's payments FAIL with this
	// code when they settle; the payer is not credited.
	RefundFailWith string `json:"refund_fail_with,omitempty"`
}

// MaxFaultDelayMS bounds both delays.
const MaxFaultDelayMS = 120_000

var failCode = regexp.MustCompile(`^[A-Z][A-Z_]{2,39}$`)

const CodeInvalidFault = "INVALID_FAULT"

func (f Fault) validate() error {
	switch {
	case f.SettleDelayMS < 0 || f.SettleDelayMS > MaxFaultDelayMS:
		return &Error{CodeInvalidFault, fmt.Sprintf("settle_delay_ms must be 0-%d", MaxFaultDelayMS)}
	case f.ResponseDelayMS < 0 || f.ResponseDelayMS > MaxFaultDelayMS:
		return &Error{CodeInvalidFault, fmt.Sprintf("response_delay_ms must be 0-%d", MaxFaultDelayMS)}
	case f.FailWith != "" && !failCode.MatchString(f.FailWith):
		return &Error{CodeInvalidFault, "fail_with must be an upper-case code such as BANK_DECLINED"}
	case f.RefundFailWith != "" && !failCode.MatchString(f.RefundFailWith):
		return &Error{CodeInvalidFault, "refund_fail_with must be an upper-case code such as REFUND_DECLINED"}
	}
	return nil
}

func (f Fault) settleDelay() time.Duration { return time.Duration(f.SettleDelayMS) * time.Millisecond }
func (f Fault) responseDelay() time.Duration {
	return time.Duration(f.ResponseDelayMS) * time.Millisecond
}

func (f Fault) copies() int {
	if f.DuplicateWebhooks {
		return 2
	}
	return 1
}

// SetFault switches faults on for one registered payee, replacing any before.
func (s *Sim) SetFault(payee string, f Fault) error {
	if err := f.validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.payees[payee]; !ok {
		return &Error{CodeUnknownPayee, payee + " is not a registered payee"}
	}
	if f == (Fault{}) {
		delete(s.faults, payee)
		return nil
	}
	s.faults[payee] = f
	return nil
}

// ClearFault switches all faults off for a payee.
func (s *Sim) ClearFault(payee string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.faults, payee)
}

// FaultFor returns the faults set for a payee (zero if none).
func (s *Sim) FaultFor(payee string) Fault {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.faults[payee]
}

// PayeeFault pairs a payee with its faults, for listing.
type PayeeFault struct {
	Payee string `json:"payee"`
	Fault
}

// Faults lists every payee with faults switched on, sorted by payee.
func (s *Sim) Faults() []PayeeFault {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]PayeeFault, 0, len(s.faults))
	for p, f := range s.faults {
		out = append(out, PayeeFault{Payee: p, Fault: f})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Payee < out[j].Payee })
	return out
}
