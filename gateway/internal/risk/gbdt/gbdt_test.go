package gbdt

import (
	"math"
	"strings"
	"testing"
)

// A hand-made two-tree model: tree 1 splits on x0 <= 1.5 (NaN goes left),
// tree 2 on x1 <= 0 with zeros sent right.
const small = `{"objective":"binary sigmoid:2","num_class":1,"num_tree_per_iteration":1,"average_output":false,
 "feature_names":["a","b"],
 "tree_info":[
  {"tree_structure":{"split_feature":0,"threshold":1.5,"decision_type":"<=","default_left":true,"missing_type":"NaN",
     "left_child":{"leaf_value":-1},"right_child":{"leaf_value":1}}},
  {"tree_structure":{"split_feature":1,"threshold":0,"decision_type":"<=","default_left":false,"missing_type":"Zero",
     "left_child":{"leaf_value":-0.25},"right_child":{"leaf_value":0.25}}},
  {"tree_structure":{"leaf_value":0.125}}
 ]}`

func TestDecisions(t *testing.T) {
	m, err := Load([]byte(small))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		x   []float64
		raw float64
	}{
		{[]float64{1, -1}, -1 - 0.25 + 0.125},
		{[]float64{1.5, -1}, -1 - 0.25 + 0.125}, // <= goes left
		{[]float64{1.6, 5}, 1 + 0.25 + 0.125},
		{[]float64{math.NaN(), -1}, -1 - 0.25 + 0.125}, // NaN, missing type NaN: default left
		{[]float64{2, 0}, 1 + 0.25 + 0.125},            // zero, missing type Zero: default right
		{[]float64{2, math.NaN()}, 1 + 0.25 + 0.125},   // NaN, not a NaN split: treated as zero
		{[]float64{2, 1e-36}, 1 + 0.25 + 0.125},        // inside LightGBM's zero band
		{[]float64{2, -1e-30}, 1 - 0.25 + 0.125},       // outside it
	}
	for i, c := range cases {
		if got := m.Raw(c.x); got != c.raw {
			t.Errorf("case %d: raw %v, want %v", i, got, c.raw)
		}
	}
	if p := m.Predict([]float64{1, -1}); math.Abs(p-1/(1+math.Exp(-2*(-1.125)))) > 1e-15 {
		t.Errorf("sigmoid:2 not applied: %v", p)
	}
	if m.Trees() != 3 || len(m.Features()) != 2 || !strings.HasPrefix(m.Version(), "gbdt-") {
		t.Errorf("metadata %d %v %s", m.Trees(), m.Features(), m.Version())
	}
}

func TestRefusesWhatItCantScore(t *testing.T) {
	bad := map[string]string{
		"multiclass":    strings.Replace(small, `"num_class":1`, `"num_class":3`, 1),
		"regression":    strings.Replace(small, `binary sigmoid:2`, `regression`, 1),
		"categorical":   strings.Replace(small, `"decision_type":"<="`, `"decision_type":"=="`, 1),
		"bad feature":   strings.Replace(small, `"split_feature":1`, `"split_feature":7`, 1),
		"random forest": strings.Replace(small, `"average_output":false`, `"average_output":true`, 1),
		"not json":      "{",
	}
	for name, doc := range bad {
		if _, err := Load([]byte(doc)); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
}
