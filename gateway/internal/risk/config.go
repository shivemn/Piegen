package risk

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// Fixed scores every payment the same. Use it to demo or test the approval
// and deny paths: "fixed:50" sends every payment to a human.
type Fixed struct{ Value int }

// Score implements Scorer.
func (f Fixed) Score(context.Context, Input) (Score, error) {
	return Score{Value: f.Value, ModelVersion: "fixed-" + strconv.Itoa(f.Value)}, nil
}

// Config picks the scorers, written the way the environment variables are:
//
//	PIEGEN_RISK_SCORER  model (default) | rules | none | fixed:<0-100>
//	PIEGEN_PAYEE_RISK   off (default) | static:<path to JSON> | detektive:<address>
type Config struct {
	Scorer string
	Payee  string
}

// FromConfig builds the scorer the config names, and a one-line description
// for the start-up log.
func FromConfig(c Config, store FeatureStore) (Scorer, string, error) {
	kind, arg, _ := strings.Cut(strings.TrimSpace(c.Scorer), ":")
	var s Scorer
	var desc string
	switch kind {
	case "", "model":
		trees, err := LoadModel()
		if err != nil {
			return nil, "", err
		}
		s, desc = Model{Store: store, Trees: trees}, "model "+trees.Version()+" (rules give the reasons)"
	case "rules":
		s, desc = Rules{Store: store}, "rules "+RulesVersion
	case "none":
		s, desc = None{}, "none: every payment scores 0"
	case "fixed":
		v, err := strconv.Atoi(arg)
		if err != nil || v < 0 || v > 100 {
			return nil, "", fmt.Errorf("risk scorer %q: want fixed:<0-100>", c.Scorer)
		}
		s, desc = Fixed{Value: v}, fmt.Sprintf("fixed: every payment scores %d", v)
	default:
		return nil, "", fmt.Errorf("risk scorer %q: want model, rules, none or fixed:<0-100>", c.Scorer)
	}

	kind, arg, _ = strings.Cut(strings.TrimSpace(c.Payee), ":")
	switch kind {
	case "", "off":
		return s, desc, nil
	case "static":
		t, err := LoadStaticPayees(arg)
		if err != nil {
			return nil, "", fmt.Errorf("payee risk: %w", err)
		}
		return WithPayee{Agent: s, Payee: t}, fmt.Sprintf("%s, plus payee risk from %s (%d payees)", desc, arg, len(t)), nil
	case "detektive":
		return nil, "", fmt.Errorf("payee risk %q: the Detektive client is not built yet; the contract is proto/piegen/risk/v1/payee_risk.proto", c.Payee)
	default:
		return nil, "", fmt.Errorf("payee risk %q: want off, static:<path> or detektive:<address>", c.Payee)
	}
}
