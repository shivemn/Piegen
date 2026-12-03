package policy

import (
	"context"
	"testing"
	"time"

	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/tester"

	"github.com/shivemn/piegen/gateway/internal/domain"
)

// The Rego unit tests (gateway/policy/*_test.rego) run as part of `go test`,
// so CI checks the rules without installing the opa CLI.
func TestRegoUnitTests(t *testing.T) {
	files, err := sources(true)
	if err != nil {
		t.Fatal(err)
	}
	modules := map[string]*ast.Module{}
	for _, f := range files {
		m, err := ast.ParseModule(f.name, f.src)
		if err != nil {
			t.Fatal(err)
		}
		modules[f.name] = m
	}
	ch, err := tester.NewRunner().Run(context.Background(), modules)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for r := range ch {
		n++
		if !r.Pass() {
			t.Errorf("%s.%s failed (err: %v)", r.Package, r.Name, r.Error)
		}
	}
	if n < 19 {
		t.Fatalf("ran %d Rego tests, expected at least 19", n)
	}
}

var now = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

func baseInput() Input {
	return Input{
		Now:   now,
		Agent: domain.Agent{ID: "agt_shopper", Status: domain.AgentActive},
		Mandate: domain.Mandate{
			ID: "man_weekly01", Version: 1, AgentID: "agt_shopper", Status: domain.MandateActive,
			PerTxnCap: domain.Rupees(800), ApprovalThreshold: domain.Rupees(500),
			AllowedPayees: []string{"grocer@okaxis"}, AllowedCategories: []string{"groceries"},
			ValidFrom: now.Add(-48 * time.Hour), ValidUntil: now.Add(5 * 24 * time.Hour),
		},
		Payment: domain.Intent{PayeeVPA: "grocer@okaxis", Category: "groceries", Amount: domain.Rupees(450)},
	}
}

func TestDecideFromGo(t *testing.T) {
	e, err := New(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		change  func(*Input)
		verdict domain.Verdict
		reasons []domain.Reason
	}{
		{"allowed", func(*Input) {}, domain.VerdictAllow, nil},
		{"needs approval", func(in *Input) { in.Payment.Amount = domain.Rupees(600) }, domain.VerdictRequireApproval, []domain.Reason{domain.ReasonOverApprovalAmount}},
		{"injected payee", func(in *Input) { in.Payment.PayeeVPA, in.Payment.Category = "refund@scam", "" }, domain.VerdictDeny, []domain.Reason{domain.ReasonPayeeNotInMandate}},
		{"expired", func(in *Input) { in.Now = in.Mandate.ValidUntil }, domain.VerdictDeny, []domain.Reason{domain.ReasonMandateNotUsable}},
		{"suspended agent", func(in *Input) { in.Agent.Status = domain.AgentSuspended }, domain.VerdictDeny, []domain.Reason{domain.ReasonAgentNotActive}},
		{"one paisa over the cap", func(in *Input) { in.Payment.Amount = domain.Rupees(800) + 1 }, domain.VerdictDeny, []domain.Reason{domain.ReasonOverPerTxnCap}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := baseInput()
			tt.change(&in)
			d, err := e.Decide(context.Background(), in)
			if err != nil {
				t.Fatal(err)
			}
			if d.Verdict != tt.verdict || len(d.Reasons) != len(tt.reasons) || d.PolicyVersion != e.Version() {
				t.Fatalf("got %+v, want %s %v", d, tt.verdict, tt.reasons)
			}
			for i := range tt.reasons {
				if d.Reasons[i] != tt.reasons[i] {
					t.Fatalf("reasons %v, want %v", d.Reasons, tt.reasons)
				}
			}
		})
	}
}

func TestVersionIsStableAndShort(t *testing.T) {
	a, _ := New(context.Background())
	b, _ := New(context.Background())
	if a.Version() != b.Version() || len(a.Version()) != 12 {
		t.Fatalf("versions %q and %q", a.Version(), b.Version())
	}
}

// Target from the design: policy evaluation under 200 µs.
func BenchmarkDecide(b *testing.B) {
	e, err := New(context.Background())
	if err != nil {
		b.Fatal(err)
	}
	in := baseInput()
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		if _, err := e.Decide(ctx, in); err != nil {
			b.Fatal(err)
		}
	}
}
