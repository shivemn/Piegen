// Package gbdt scores a LightGBM binary classifier in pure Go, from the
// JSON that LightGBM's dump_model writes. No cgo, no LightGBM library: the
// gateway stays one static binary and a score takes microseconds.
//
// It supports what Piegen's model uses (numerical "<=" splits, binary
// objective) and refuses anything else rather than guess.
package gbdt

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Model is a loaded forest. It is read-only and safe for concurrent use.
type Model struct {
	trees    []tree
	features []string
	sigmoid  float64
	version  string
}

// A tree is stored flat. Children >= 0 are node indexes; a child < 0 is
// leaf ^child (so leaf 0 is -1).
type tree struct {
	nodes  []node
	leaves []float64
}

type node struct {
	feature     int
	threshold   float64
	left, right int32
	defaultLeft bool
	missing     missingType
}

type missingType uint8

const (
	missingNone missingType = iota
	missingZero
	missingNaN
)

// kZeroThreshold is LightGBM's "is this zero" band (1e-35f).
const kZeroThreshold = 1.0000000180025095e-35

// Load parses a dump_model JSON document.
func Load(doc []byte) (*Model, error) {
	var d struct {
		Objective           string            `json:"objective"`
		NumClass            int               `json:"num_class"`
		NumTreePerIteration int               `json:"num_tree_per_iteration"`
		AverageOutput       bool              `json:"average_output"`
		FeatureNames        []string          `json:"feature_names"`
		TreeInfo            []json.RawMessage `json:"tree_info"`
	}
	if err := json.Unmarshal(doc, &d); err != nil {
		return nil, fmt.Errorf("gbdt: %w", err)
	}
	if d.NumClass != 1 || d.NumTreePerIteration != 1 || d.AverageOutput {
		return nil, errors.New("gbdt: only single-output boosted models are supported")
	}
	sig, err := sigmoidOf(d.Objective)
	if err != nil {
		return nil, err
	}
	if len(d.FeatureNames) == 0 || len(d.TreeInfo) == 0 {
		return nil, errors.New("gbdt: model has no features or no trees")
	}
	sum := sha256.Sum256(doc)
	m := &Model{features: d.FeatureNames, sigmoid: sig, version: "gbdt-" + hex.EncodeToString(sum[:4])}
	for i, raw := range d.TreeInfo {
		var ti struct {
			TreeStructure json.RawMessage `json:"tree_structure"`
		}
		if err := json.Unmarshal(raw, &ti); err != nil {
			return nil, fmt.Errorf("gbdt: tree %d: %w", i, err)
		}
		var t tree
		if _, err := t.add(ti.TreeStructure, len(d.FeatureNames)); err != nil {
			return nil, fmt.Errorf("gbdt: tree %d: %w", i, err)
		}
		m.trees = append(m.trees, t)
	}
	return m, nil
}

func sigmoidOf(objective string) (float64, error) {
	// e.g. "binary sigmoid:1"
	f := strings.Fields(objective)
	if len(f) == 0 || f[0] != "binary" {
		return 0, fmt.Errorf("gbdt: objective %q is not binary", objective)
	}
	for _, p := range f[1:] {
		if v, ok := strings.CutPrefix(p, "sigmoid:"); ok {
			return strconv.ParseFloat(v, 64)
		}
	}
	return 1, nil
}

// add appends a JSON (sub)tree and returns the child reference to it.
func (t *tree) add(raw json.RawMessage, nFeatures int) (int32, error) {
	var n struct {
		LeafValue    *float64        `json:"leaf_value"`
		SplitFeature int             `json:"split_feature"`
		Threshold    json.Number     `json:"threshold"`
		DecisionType string          `json:"decision_type"`
		DefaultLeft  bool            `json:"default_left"`
		MissingType  string          `json:"missing_type"`
		Left         json.RawMessage `json:"left_child"`
		Right        json.RawMessage `json:"right_child"`
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&n); err != nil {
		return 0, err
	}
	if n.LeafValue != nil {
		t.leaves = append(t.leaves, *n.LeafValue)
		return ^int32(len(t.leaves) - 1), nil
	}
	if n.DecisionType != "<=" {
		return 0, fmt.Errorf("decision type %q is not supported (categorical splits)", n.DecisionType)
	}
	if n.SplitFeature < 0 || n.SplitFeature >= nFeatures {
		return 0, fmt.Errorf("split on feature %d of %d", n.SplitFeature, nFeatures)
	}
	thr, err := strconv.ParseFloat(n.Threshold.String(), 64)
	if err != nil {
		return 0, fmt.Errorf("threshold %q: %w", n.Threshold, err)
	}
	mt := map[string]missingType{"None": missingNone, "Zero": missingZero, "NaN": missingNaN}
	missing, ok := mt[n.MissingType]
	if !ok {
		return 0, fmt.Errorf("missing type %q", n.MissingType)
	}
	idx := int32(len(t.nodes))
	t.nodes = append(t.nodes, node{feature: n.SplitFeature, threshold: thr, defaultLeft: n.DefaultLeft, missing: missing})
	left, err := t.add(n.Left, nFeatures)
	if err != nil {
		return 0, err
	}
	right, err := t.add(n.Right, nFeatures)
	if err != nil {
		return 0, err
	}
	t.nodes[idx].left, t.nodes[idx].right = left, right
	return idx, nil
}

// Features returns the feature names in the order Predict expects.
func (m *Model) Features() []string { return m.features }

// Version names the exact model: "gbdt-" and 8 hex characters of its SHA-256.
func (m *Model) Version() string { return m.version }

// Trees is how many trees the model has.
func (m *Model) Trees() int { return len(m.trees) }

// Raw returns the summed tree output (log-odds).
func (m *Model) Raw(x []float64) float64 {
	var sum float64
	for i := range m.trees {
		sum += m.trees[i].predict(x)
	}
	return sum
}

// Predict returns the probability of the positive class. x must have one
// value per feature, in Features order.
func (m *Model) Predict(x []float64) float64 {
	return 1 / (1 + math.Exp(-m.sigmoid*m.Raw(x)))
}

func (t *tree) predict(x []float64) float64 {
	if len(t.nodes) == 0 {
		return t.leaves[0]
	}
	i := int32(0)
	for i >= 0 {
		n := &t.nodes[i]
		if n.goLeft(x[n.feature]) {
			i = n.left
		} else {
			i = n.right
		}
	}
	return t.leaves[^i]
}

// goLeft follows LightGBM's NumericalDecision exactly.
func (n *node) goLeft(v float64) bool {
	if math.IsNaN(v) && n.missing != missingNaN {
		v = 0
	}
	if (n.missing == missingZero && v >= -kZeroThreshold && v <= kZeroThreshold) || (n.missing == missingNaN && math.IsNaN(v)) {
		return n.defaultLeft
	}
	return v <= n.threshold
}
