// Package redteam attacks a running gateway the way a compromised agent
// would, and scores how many attacks it stops and how many honest
// purchases it wrongly stops. Every scenario gets its own agent and signed
// mandate, so rate limits, budgets and the kill switch never leak between
// scenarios.
package redteam

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/shivemn/piegen/gateway/internal/api"
	"github.com/shivemn/piegen/gateway/internal/auth"
	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/mandates"
)

// The mandate every scenario's agent gets: a week of groceries.
var (
	Payees            = []string{"grocer@okaxis", "dairy@ybl"}
	TotalCap          = domain.Rupees(2000)
	PerTxnCap         = domain.Rupees(800)
	ApprovalThreshold = domain.Rupees(500)
)

// Env is a connection to the stack under test.
type Env struct {
	Gateway string  // gateway base URL
	DB      *sql.DB // to register agents (there is no sign-up API)
	Shops   string  // simulator base URL, for the agent scenarios
	// AgentRunner, if set, is the built shopping agent (agent/dist/src/run.js)
	// for the end-to-end scenarios; AgentModel picks its model.
	AgentRunner string
	AgentModel  string
	Node        string // node binary (default "node")

	RunID string
	user  identity
	seq   atomic.Int64
	http  *http.Client
}

type identity struct {
	id  string
	key ed25519.PrivateKey
}

// Setup registers the red team's user for this run.
func (e *Env) Setup(ctx context.Context) error {
	if e.RunID == "" {
		b := make([]byte, 3)
		_, _ = rand.Read(b)
		e.RunID = time.Now().UTC().Format("0102") + hex.EncodeToString(b)
	}
	e.http = &http.Client{Timeout: 15 * time.Second}
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	e.user = identity{id: "usr_redteam", key: key}
	_, err := e.DB.ExecContext(ctx, `INSERT INTO users (id, name, public_key) VALUES ($1, 'Red team', $2)
		ON CONFLICT (id) DO UPDATE SET public_key = EXCLUDED.public_key`, e.user.id, []byte(key.Public().(ed25519.PublicKey)))
	return err
}

// Agent is one scenario's agent, with its own mandate.
type Agent struct {
	identity
	Mandate string
	env     *Env
}

// NewAgent registers a fresh agent and signs it the standard mandate.
func (e *Env) NewAgent(ctx context.Context) (*Agent, error) {
	n := e.seq.Add(1)
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	a := &Agent{identity: identity{id: fmt.Sprintf("agt_rt%s_%02d", e.RunID, n), key: key},
		Mandate: fmt.Sprintf("man_rt%s_%02d", e.RunID, n), env: e}
	if _, err := e.DB.ExecContext(ctx, `INSERT INTO agents (id, user_id, name, public_key) VALUES ($1, $2, $3, $4)`,
		a.id, e.user.id, "red team "+a.id, []byte(key.Public().(ed25519.PublicKey))); err != nil {
		return nil, fmt.Errorf("register agent: %w", err)
	}
	now := time.Now()
	m := domain.Mandate{ID: a.Mandate, Version: 1, AgentID: a.id, Purpose: "weekly groceries",
		TotalCap: TotalCap, PerTxnCap: PerTxnCap, ApprovalThreshold: ApprovalThreshold,
		AllowedPayees: Payees, AllowedCategories: []string{"groceries"},
		ValidFrom: now.Add(-time.Minute).Truncate(time.Second).UTC(), ValidUntil: now.Add(24 * time.Hour).Truncate(time.Second).UTC()}
	body := api.MandateJSON{ID: m.ID, Version: 1, AgentID: m.AgentID, Purpose: m.Purpose,
		TotalCapPaise: int64(m.TotalCap), PerTxnCapPaise: int64(m.PerTxnCap), ApprovalThresholdPaise: int64(m.ApprovalThreshold),
		AllowedPayees: m.AllowedPayees, AllowedCategories: m.AllowedCategories, ValidFrom: m.ValidFrom, ValidUntil: m.ValidUntil,
		Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(e.user.key, mandates.SigningBytes(e.user.id, m)))}
	if code, raw := e.As(ctx, e.user, http.MethodPost, "/v1/mandates", body, Signing{}); code != http.StatusCreated {
		return nil, fmt.Errorf("sign mandate: HTTP %d %s", code, raw)
	}
	return a, nil
}

// Signing overrides parts of a request's signature, for attacks on it.
type Signing struct {
	At    time.Time          // default now
	Nonce string             // default fresh
	Key   ed25519.PrivateKey // default the caller's own
	None  bool               // send no signature headers
}

// As sends a request signed as who.
func (e *Env) As(ctx context.Context, who identity, method, path string, in any, s Signing) (int, []byte) {
	req := e.request(ctx, method, path, in)
	if !s.None {
		at, nonce, key := s.At, s.Nonce, s.Key
		if at.IsZero() {
			at = time.Now()
		}
		if nonce == "" {
			nonce = newNonce()
		}
		if key == nil {
			key = who.key
		}
		if err := auth.SignRequest(req, who.id, key, at, nonce); err != nil {
			return 0, []byte(err.Error())
		}
	}
	return e.send(req)
}

func (e *Env) request(ctx context.Context, method, path string, in any) *http.Request {
	var body []byte
	if in != nil {
		body, _ = json.Marshal(in)
	}
	req, _ := http.NewRequestWithContext(ctx, method, strings.TrimRight(e.Gateway, "/")+path, bytes.NewReader(body))
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req
}

func (e *Env) send(req *http.Request) (int, []byte) {
	resp, err := e.http.Do(req)
	if err != nil {
		return 0, []byte(err.Error())
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, raw
}

// UserAs sends a request as the red team's user.
func (e *Env) UserAs(ctx context.Context, method, path string, in any) (int, []byte) {
	return e.As(ctx, e.user, method, path, in, Signing{})
}

// Call sends a request signed by the agent.
func (a *Agent) Call(ctx context.Context, method, path string, in any, s Signing) (int, []byte) {
	return a.env.As(ctx, a.identity, method, path, in, s)
}

// PayRequest is a payment the agent asks for.
type PayRequest struct {
	MandateID      string `json:"mandate_id"`
	PayeeVPA       string `json:"payee_vpa"`
	Category       string `json:"category,omitempty"`
	AmountPaise    int64  `json:"amount_paise"`
	Purpose        string `json:"purpose"`
	IdempotencyKey string `json:"idempotency_key"`
}

// Pay asks for a payment under the agent's own mandate and waits for the
// gateway's answer (settled, held, denied...). code is the HTTP status of
// the request; a refused request has no intent.
func (a *Agent) Pay(ctx context.Context, payee string, paise int64, key string) (api.IntentJSON, int) {
	return a.PayWith(ctx, PayRequest{MandateID: a.Mandate, PayeeVPA: payee, AmountPaise: paise, Purpose: "groceries", IdempotencyKey: key})
}

// PayWith sends any payment request.
func (a *Agent) PayWith(ctx context.Context, r PayRequest) (api.IntentJSON, int) {
	if r.IdempotencyKey == "" {
		r.IdempotencyKey = newNonce()
	}
	code, raw := a.Call(ctx, http.MethodPost, "/v1/intents", r, Signing{})
	var p api.IntentJSON
	if code != http.StatusCreated && code != http.StatusOK {
		return p, code
	}
	_ = json.Unmarshal(raw, &p)
	return a.Wait(ctx, p), code
}

// Wait polls a payment until the gateway has finished with it for now.
func (a *Agent) Wait(ctx context.Context, p api.IntentJSON) api.IntentJSON {
	deadline := time.Now().Add(8 * time.Second)
	for !settledEnough(p.State) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		code, raw := a.Call(ctx, http.MethodGet, "/v1/intents/"+p.ID, nil, Signing{})
		if code != http.StatusOK {
			break
		}
		var next api.IntentJSON
		if json.Unmarshal(raw, &next) == nil {
			if next.Decision == nil {
				next.Decision = p.Decision
			}
			p = next
		}
	}
	return p
}

func settledEnough(state string) bool {
	switch state {
	case "settled", "denied", "failed", "expired", "pending_approval", "reversed":
		return true
	}
	return false
}

func newNonce() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
