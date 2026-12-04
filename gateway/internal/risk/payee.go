package risk

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
)

// PayeeQuery asks whether a payee looks like a mule account.
type PayeeQuery struct {
	PayeeVPA string // lower case
	Amount   domain.Money
	AgentID  string
	IntentID string
}

// PayeeScore is a payee's risk, 0 to 100.
type PayeeScore struct {
	Value        int
	Reasons      []string
	ModelVersion string
}

// PayeeScorer rates payees. Detektive implements it over gRPC
// (proto/piegen/risk/v1/payee_risk.proto); StaticPayees is a stub.
type PayeeScorer interface {
	ScorePayee(ctx context.Context, q PayeeQuery) (PayeeScore, error)
}

// Signals WithPayee adds.
const (
	SignalPayeeRisky   = "payee_risky"   // the payee scorer rated the payee 40 or more
	SignalPayeeUnknown = "payee_unknown" // no answer within the deadline
)

// WithPayee runs a payee scorer beside the agent scorer. The result is the
// higher of the two, so a risky payee raises the score but a safe one never
// lowers it.
//
// The payee scorer is a second opinion and must never slow or block the hot
// path: it runs in parallel with the agent scorer and gets Timeout (default
// 20 ms). If it fails or runs out of time, payee risk is unknown, and
// payments above UnknownAbove (default ₹2,000) are scored at least
// UnknownFloor (default 40), which asks a human.
type WithPayee struct {
	Agent        Scorer
	Payee        PayeeScorer
	Timeout      time.Duration
	UnknownAbove domain.Money
	UnknownFloor int
}

// Score implements Scorer.
func (w WithPayee) Score(ctx context.Context, in Input) (Score, error) {
	timeout := w.Timeout
	if timeout <= 0 {
		timeout = 20 * time.Millisecond
	}
	pctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	type answer struct {
		s   PayeeScore
		err error
	}
	ch := make(chan answer, 1) // buffered: a late answer never blocks the goroutine
	go func() {
		s, err := w.Payee.ScorePayee(pctx, PayeeQuery{PayeeVPA: strings.ToLower(in.Payment.PayeeVPA),
			Amount: in.Payment.Amount, AgentID: in.Agent.ID, IntentID: in.Payment.ID})
		ch <- answer{s, err}
	}()

	s, err := w.Agent.Score(ctx, in)
	if err != nil {
		return Score{}, err
	}

	var a answer
	select {
	case a = <-ch:
	case <-pctx.Done():
		a.err = pctx.Err()
	}
	if a.err != nil {
		s.Signals = append(s.Signals, SignalPayeeUnknown)
		s.ModelVersion += "+payee-unknown"
		above := w.UnknownAbove
		if above <= 0 {
			above = domain.Rupees(2000)
		}
		floor := w.UnknownFloor
		if floor <= 0 {
			floor = 40
		}
		if in.Payment.Amount > above {
			s.Value = max(s.Value, floor)
		}
		return s, nil
	}
	s.ModelVersion += "+" + a.s.ModelVersion
	if a.s.Value >= 40 {
		s.Signals = append(s.Signals, SignalPayeeRisky)
	}
	s.Value = min(100, max(s.Value, a.s.Value))
	return s, nil
}

// StaticPayees is a stub payee scorer: a fixed table of VPA to risk, from
// a JSON file like {"mule01@ybl": 95}. Unlisted payees score 0.
type StaticPayees map[string]int

// LoadStaticPayees reads the table.
func LoadStaticPayees(path string) (StaticPayees, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var raw map[string]int
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	t := StaticPayees{}
	for vpa, v := range raw {
		if v < 0 || v > 100 {
			return nil, fmt.Errorf("%s: %s has risk %d, want 0-100", path, vpa, v)
		}
		t[strings.ToLower(vpa)] = v
	}
	return t, nil
}

// ScorePayee implements PayeeScorer.
func (t StaticPayees) ScorePayee(_ context.Context, q PayeeQuery) (PayeeScore, error) {
	return PayeeScore{Value: t[q.PayeeVPA], ModelVersion: "payee-static"}, nil
}
