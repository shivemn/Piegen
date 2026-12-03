package risk

import (
	"context"
	"encoding/csv"
	"math"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/risk/gbdt"
)

// parityRow is one payment from ml/train.ipynb: the raw inputs, the features
// and rules score Python computed, and LightGBM's own probability.
type parityRow struct {
	f        Features
	in       Input
	features []float64
	rules    int
	p        float64
}

func loadParity(t testing.TB) []parityRow {
	t.Helper()
	fh, err := os.Open("testdata/parity.csv")
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	recs, err := csv.NewReader(fh).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	col := map[string]int{}
	for i, name := range recs[0] {
		col[name] = i
	}
	var out []parityRow
	for _, r := range recs[1:] {
		num := func(name string) float64 {
			v, err := strconv.ParseFloat(r[col[name]], 64)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return v
		}
		row := parityRow{
			f: Features{Payments: int(num("n")), Mean: num("mean"), M2: num("m2"),
				KnownPayee: num("known_payee") == 1, Attempts: int(num("attempts"))},
			in: Input{
				Now: time.Date(2026, 12, 3, int(num("hour_ist")), 17, 0, 0, ist),
				Mandate: domain.Mandate{ApprovalThreshold: domain.Money(num("threshold_paise")),
					PerTxnCap: domain.Money(num("cap_paise"))},
				Payment: domain.Intent{Amount: domain.Money(num("amount_paise"))},
			},
			rules: int(num("rules_score")),
			p:     num("p"),
		}
		for _, name := range ModelFeatureNames {
			row.features = append(row.features, num(name))
		}
		out = append(out, row)
	}
	return out
}

func model(t testing.TB) *gbdt.Model {
	t.Helper()
	m, err := LoadModel()
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// Task 26's bar: Go and Python agree within 1e-6 on 1,000 samples, both on
// the model alone (Python's features in) and end to end (Go's own features).
func TestParityWithPython(t *testing.T) {
	m, rows := model(t), loadParity(t)
	if len(rows) != 1000 {
		t.Fatalf("%d parity rows, want 1000", len(rows))
	}
	var worstModel, worstEnd, worstFeature float64
	for i, r := range rows {
		goFeatures := ModelFeatures(r.f, r.in)
		for j, v := range goFeatures {
			if d := math.Abs(v - r.features[j]); d > 1e-9*math.Max(1, math.Abs(v)) {
				t.Fatalf("row %d feature %s: Go %v, Python %v", i, ModelFeatureNames[j], v, r.features[j])
			} else {
				worstFeature = math.Max(worstFeature, d)
			}
		}
		pModel, pEnd := m.Predict(r.features), m.Predict(goFeatures)
		worstModel = math.Max(worstModel, math.Abs(pModel-r.p))
		worstEnd = math.Max(worstEnd, math.Abs(pEnd-r.p))
		if math.Abs(pModel-r.p) > 1e-6 || math.Abs(pEnd-r.p) > 1e-6 {
			t.Fatalf("row %d: Python %v, Go %v (Go features: %v)", i, r.p, pModel, pEnd)
		}
		if got := score(RulesConfig{}.withDefaults(), r.f, r.in).Value; got != r.rules {
			t.Fatalf("row %d: rules score Go %d, Python %d", i, got, r.rules)
		}
	}
	t.Logf("largest differences: model %.3g, end to end %.3g, features %.3g", worstModel, worstEnd, worstFeature)
}

func TestModelScorer(t *testing.T) {
	m := model(t)
	rows := loadParity(t)
	var high, low *parityRow
	for i := range rows {
		if rows[i].p > 0.9 && high == nil {
			high = &rows[i]
		}
		if rows[i].p < 0.01 && low == nil {
			low = &rows[i]
		}
	}
	for _, c := range []struct {
		row  *parityRow
		want func(int) bool
	}{{high, func(s int) bool { return s > 75 }}, {low, func(s int) bool { return s < 40 }}} {
		s, err := Model{Store: fakeStore{f: c.row.f}, Trees: m}.Score(context.Background(), c.row.in)
		if err != nil || !c.want(s.Value) || s.ModelVersion != m.Version() {
			t.Fatalf("score %+v err %v (python p %v)", s, err, c.row.p)
		}
		if s.Value != int(math.Round(c.row.p*100)) {
			t.Fatalf("score %d, python p %v", s.Value, c.row.p)
		}
	}
	if _, err := (Model{Store: fakeStore{err: context.DeadlineExceeded}, Trees: m}).Score(context.Background(), rows[0].in); err == nil {
		t.Fatal("store error must surface")
	}
}

func TestEmbeddedModel(t *testing.T) {
	m := model(t)
	if m.Trees() < 10 || len(m.Version()) != len("gbdt-")+8 {
		t.Fatalf("trees %d, version %q", m.Trees(), m.Version())
	}
}

// Target from the design: the model adds microseconds, not milliseconds.
func BenchmarkPredict(b *testing.B) {
	m := model(b)
	x := loadParity(b)[0].features
	b.ReportAllocs()
	for b.Loop() {
		m.Predict(x)
	}
}
