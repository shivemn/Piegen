// Package policy evaluates the embedded Rego payment policy in-process with
// OPA (ADR 2). One prepared query is compiled at start-up and reused.
package policy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"time"

	"github.com/open-policy-agent/opa/v1/rego"

	"github.com/shivemn/piegen/gateway/internal/domain"
	policyfiles "github.com/shivemn/piegen/gateway/policy"
)

const query = "data.piegen.payment.decision"

// Input is everything the policy looks at.
type Input struct {
	Now     time.Time
	Agent   domain.Agent
	Mandate domain.Mandate
	// Payment's Category must be the payee's verified category (from the
	// merchant directory), never the agent's claim.
	Payment domain.Intent
	// Recent is this agent's other payments in the last few minutes that
	// moved or are moving money.
	Recent []Recent
}

// Recent is one of the agent's recent payments.
type Recent struct {
	PayeeVPA string
	Amount   domain.Money
}

// Decision is the policy's answer and the version of the rules that gave it.
type Decision struct {
	Verdict       domain.Verdict
	Reasons       []domain.Reason
	PolicyVersion string
}

// Engine holds the compiled policy. It is safe for concurrent use.
type Engine struct {
	query   rego.PreparedEvalQuery
	version string
}

// New compiles the embedded policy (test files excluded).
func New(ctx context.Context) (*Engine, error) {
	files, err := sources(false)
	if err != nil {
		return nil, err
	}
	opts := []func(*rego.Rego){rego.Query(query)}
	for _, f := range files {
		opts = append(opts, rego.Module(f.name, f.src))
	}
	pq, err := rego.New(opts...).PrepareForEval(ctx)
	if err != nil {
		return nil, fmt.Errorf("policy: compile: %w", err)
	}
	return &Engine{query: pq, version: version(files)}, nil
}

// Version identifies the exact rules in use: the first 12 hex characters of
// a SHA-256 over every policy file's name and content.
func (e *Engine) Version() string { return e.version }

// Decide evaluates one payment. Any failure to get a well-formed answer is
// an error, and the pipeline treats errors as deny.
func (e *Engine) Decide(ctx context.Context, in Input) (Decision, error) {
	doc, err := in.document()
	if err != nil {
		return Decision{}, err
	}
	rs, err := e.query.Eval(ctx, rego.EvalInput(doc))
	if err != nil {
		return Decision{}, fmt.Errorf("policy: eval: %w", err)
	}
	if len(rs) != 1 || len(rs[0].Expressions) != 1 {
		return Decision{}, fmt.Errorf("policy: no decision for this input")
	}
	out, ok := rs[0].Expressions[0].Value.(map[string]any)
	if !ok {
		return Decision{}, fmt.Errorf("policy: decision is %T, not an object", rs[0].Expressions[0].Value)
	}

	d := Decision{Verdict: domain.Verdict(fmt.Sprint(out["verdict"])), PolicyVersion: e.version}
	if domain.Strictest(d.Verdict) != d.Verdict { // unknown verdicts come back as deny
		return Decision{}, fmt.Errorf("policy: unknown verdict %q", d.Verdict)
	}
	reasons, _ := out["reasons"].([]any)
	for _, r := range reasons {
		d.Reasons = append(d.Reasons, domain.Reason(fmt.Sprint(r)))
	}
	if d.Verdict != domain.VerdictAllow && len(d.Reasons) == 0 {
		return Decision{}, fmt.Errorf("policy: %s without a reason", d.Verdict)
	}
	return d, nil
}

// document turns the input into plain JSON values, the form OPA expects.
// Times are RFC 3339 strings and money is integer paise.
func (in Input) document() (any, error) {
	m, p := in.Mandate, in.Payment
	recent := make([]map[string]any, 0, len(in.Recent))
	for _, r := range in.Recent {
		recent = append(recent, map[string]any{"payee_vpa": r.PayeeVPA, "amount_paise": int64(r.Amount)})
	}
	raw, err := json.Marshal(map[string]any{
		"now":   in.Now.UTC().Format(time.RFC3339Nano),
		"agent": map[string]any{"id": in.Agent.ID, "status": string(in.Agent.Status)},
		"mandate": map[string]any{
			"id": m.ID, "version": m.Version, "agent_id": m.AgentID, "status": string(m.Status),
			"per_txn_cap_paise": int64(m.PerTxnCap), "approval_threshold_paise": int64(m.ApprovalThreshold),
			"allowed_payees": nonNil(m.AllowedPayees), "allowed_categories": nonNil(m.AllowedCategories),
			"valid_from": m.ValidFrom.UTC().Format(time.RFC3339Nano), "valid_until": m.ValidUntil.UTC().Format(time.RFC3339Nano),
		},
		"payment": map[string]any{"payee_vpa": p.PayeeVPA, "category": p.Category, "amount_paise": int64(p.Amount)},
		"recent":  recent,
	})
	if err != nil {
		return nil, err
	}
	var doc any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // keep paise exact
	return doc, dec.Decode(&doc)
}

type file struct{ name, src string }

// sources returns the embedded .rego files sorted by name, with or without tests.
func sources(withTests bool) ([]file, error) {
	names, err := fs.Glob(policyfiles.FS, "*.rego")
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	var out []file
	for _, n := range names {
		if !withTests && strings.HasSuffix(n, "_test.rego") {
			continue
		}
		b, err := fs.ReadFile(policyfiles.FS, n)
		if err != nil {
			return nil, err
		}
		out = append(out, file{name: n, src: string(b)})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("policy: no .rego files embedded")
	}
	return out, nil
}

func version(files []file) string {
	h := sha256.New()
	for _, f := range files {
		h.Write([]byte(f.name))
		h.Write([]byte{0})
		h.Write([]byte(f.src))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
