package risk

import (
	"context"
	_ "embed"
	"fmt"
	"math"
	"slices"

	"github.com/shivemn/piegen/gateway/internal/risk/gbdt"
)

// ModelFeatureNames are the model's inputs, in order. They mirror
// ml/piegen_ml/features.py; testdata/parity.csv checks the two agree.
var ModelFeatureNames = []string{
	"log_amount", "amount_z", "amount_to_mean", "history_log", "new_payee",
	"attempts_10m", "hour_of_day", "to_threshold", "to_cap",
}

// ModelFeatures computes the model's inputs for one payment.
func ModelFeatures(f Features, in Input) []float64 {
	amount := float64(in.Payment.Amount)
	z := 0.0
	if f.Payments >= 2 {
		std := math.Max(f.Std(), math.Max(0.1*f.Mean, 100))
		z = min(max((amount-f.Mean)/std, -10), 50)
	}
	toMean := 1.0
	if f.Payments >= 1 && f.Mean > 0 {
		toMean = min(amount/f.Mean, 100)
	}
	newPayee := 1.0
	if f.KnownPayee {
		newPayee = 0
	}
	return []float64{
		math.Log1p(amount / 100),
		z,
		toMean,
		math.Log1p(float64(f.Payments)),
		newPayee,
		float64(f.Attempts),
		float64(in.Now.In(ist).Hour()),
		amount / float64(in.Mandate.ApprovalThreshold),
		amount / float64(in.Mandate.PerTxnCap),
	}
}

//go:embed model/piegen-risk.json
var embeddedModel []byte

// LoadModel loads the model trained in ml/train.ipynb and built into the
// binary, and checks it expects exactly ModelFeatureNames.
func LoadModel() (*gbdt.Model, error) {
	m, err := gbdt.Load(embeddedModel)
	if err != nil {
		return nil, err
	}
	if !slices.Equal(m.Features(), ModelFeatureNames) {
		return nil, fmt.Errorf("risk: model features %v, gateway computes %v", m.Features(), ModelFeatureNames)
	}
	return m, nil
}

// Model is the stage-2 scorer: the LightGBM model gives the score, and the
// rules give the reasons a person sees. One feature lookup serves both.
type Model struct {
	Store  FeatureStore
	Trees  *gbdt.Model
	Config RulesConfig // for the rules that explain the score
}

// Score implements Scorer.
func (m Model) Score(ctx context.Context, in Input) (Score, error) {
	f, err := m.Store.Features(ctx, in.Agent.ID, in.Payment.ID, in.Payment.PayeeVPA, in.Now)
	if err != nil {
		return Score{}, fmt.Errorf("risk: features: %w", err)
	}
	p := m.Trees.Predict(ModelFeatures(f, in))
	why := score(m.Config.withDefaults(), f, in)
	return Score{Value: int(math.Round(p * 100)), ModelVersion: m.Trees.Version(), Signals: why.Signals}, nil
}
