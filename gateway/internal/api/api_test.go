package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shivemn/piegen/gateway/internal/auth"
	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/intents"
	"github.com/shivemn/piegen/gateway/internal/mandates"
)

var now = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

// keyStore exposes the mandate store's users and agents to auth.
type keyStore struct {
	users  map[string]ed25519.PublicKey
	agents map[string]ed25519.PublicKey
}

func (k keyStore) LookupKey(_ context.Context, id string) (auth.Principal, error) {
	if pub, ok := k.users[id]; ok {
		return auth.Principal{Kind: auth.KindUser, ID: id, UserID: id, PublicKey: pub}, nil
	}
	if pub, ok := k.agents[id]; ok {
		return auth.Principal{Kind: auth.KindAgent, ID: id, UserID: "usr_shi", PublicKey: pub}, nil
	}
	return auth.Principal{}, auth.ErrUnknownKey
}

type client struct {
	t       *testing.T
	h       http.Handler
	keyID   string
	key     ed25519.PrivateKey
	counter atomic.Int64
}

func (c *client) do(method, path string, body any) (*httptest.ResponseRecorder, map[string]any) {
	c.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	r := httptest.NewRequest(method, path, &buf)
	nonce := "test-nonce-" + strconv.FormatInt(1_000_000+c.counter.Add(1), 10)
	if err := auth.SignRequest(r, c.keyID, c.key, now, nonce); err != nil {
		c.t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, r)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

func setup(t *testing.T) (shi, agent *client) {
	t.Helper()
	return setupWith(t, nil)
}

func setupWith(t *testing.T, change func(*Deps)) (shi, agent *client) {
	t.Helper()
	shiPub, shiKey, _ := ed25519.GenerateKey(nil)
	agentPub, agentKey, _ := ed25519.GenerateKey(nil)

	intentStore = intents.NewMemStore()
	intentStore.Mandates["man_weekly01"] = domain.Mandate{ID: "man_weekly01", Version: 1, AgentID: "agt_shopper"}

	st := mandates.NewMemStore()
	st.Users["usr_shi"] = shiPub
	st.Agents["agt_shopper"] = "usr_shi"

	deps := Deps{
		Verifier: &auth.Verifier{
			Keys:   keyStore{users: st.Users, agents: map[string]ed25519.PublicKey{"agt_shopper": agentPub}},
			Nonces: &auth.MemoryNonces{Now: func() time.Time { return now }},
			Now:    func() time.Time { return now },
		},
		Mandates: &mandates.Service{Store: st, Now: func() time.Time { return now }},
		Intents:  &intents.Service{Store: intentStore, Now: func() time.Time { return now }},
	}
	if change != nil {
		change(&deps)
	}
	h := Handler(deps)
	return &client{t: t, h: h, keyID: "usr_shi", key: shiKey}, &client{t: t, h: h, keyID: "agt_shopper", key: agentKey}
}

func weekly(version int) MandateJSON {
	return MandateJSON{
		ID: "man_weekly01", Version: version, AgentID: "agt_shopper", Purpose: "weekly groceries",
		TotalCapPaise: 200000, PerTxnCapPaise: 80000, ApprovalThresholdPaise: 50000,
		AllowedPayees: []string{"grocer@okaxis"}, AllowedCategories: []string{"groceries"},
		ValidFrom: now, ValidUntil: now.Add(7 * 24 * time.Hour),
	}
}

// signViaPreview does what the dashboard will: ask for the signing bytes,
// sign them with the user's key in the browser, attach the signature.
func signViaPreview(t *testing.T, c *client, m MandateJSON) MandateJSON {
	t.Helper()
	rec, out := c.do(http.MethodPost, "/v1/mandates/preview", m)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview: %d %v", rec.Code, out)
	}
	raw, _ := base64.StdEncoding.DecodeString(out["signing_bytes"].(string))
	m.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(c.key, raw))
	return m
}

func TestMandateLifecycleOverHTTP(t *testing.T) {
	shi, _ := setup(t)

	rec, out := shi.do(http.MethodPost, "/v1/mandates", signViaPreview(t, shi, weekly(1)))
	if rec.Code != http.StatusCreated || out["status"] != "active" || out["user_id"] != "usr_shi" {
		t.Fatalf("create: %d %v", rec.Code, out)
	}

	rec, out = shi.do(http.MethodGet, "/v1/mandates/man_weekly01", nil)
	if rec.Code != http.StatusOK || out["total_cap_paise"] != float64(200000) {
		t.Fatalf("get: %d %v", rec.Code, out)
	}

	v2 := weekly(2)
	v2.TotalCapPaise = 300000
	rec, out = shi.do(http.MethodPost, "/v1/mandates/man_weekly01/versions", signViaPreview(t, shi, v2))
	if rec.Code != http.StatusCreated || out["version"] != float64(2) {
		t.Fatalf("new version: %d %v", rec.Code, out)
	}

	rec, out = shi.do(http.MethodPost, "/v1/mandates/man_weekly01/revoke", nil)
	if rec.Code != http.StatusOK || out["status"] != "revoked" {
		t.Fatalf("revoke: %d %v", rec.Code, out)
	}
	rec, out = shi.do(http.MethodPost, "/v1/mandates/man_weekly01/revoke", nil)
	if rec.Code != http.StatusConflict || out["error"] != "not_active" {
		t.Fatalf("revoke twice: %d %v", rec.Code, out)
	}
}

// Task 14's done-criterion, end to end: terms edited after signing are refused.
func TestEditedMandateIsRefusedOverHTTP(t *testing.T) {
	shi, _ := setup(t)
	m := signViaPreview(t, shi, weekly(1))
	m.TotalCapPaise = 2000000 // edited after signing

	rec, out := shi.do(http.MethodPost, "/v1/mandates", m)
	if rec.Code != http.StatusUnprocessableEntity || out["error"] != "bad_mandate_signature" {
		t.Fatalf("got %d %v", rec.Code, out)
	}
	rec, _ = shi.do(http.MethodGet, "/v1/mandates/man_weekly01", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("a refused mandate must not exist: %d", rec.Code)
	}
}

func TestMandateAPIRefusals(t *testing.T) {
	shi, agent := setup(t)

	// An agent can never create or change its own mandate.
	rec, out := agent.do(http.MethodPost, "/v1/mandates", weekly(1))
	if rec.Code != http.StatusForbidden || out["error"] != "wrong_principal" {
		t.Fatalf("agent creating a mandate: %d %v", rec.Code, out)
	}

	bad := weekly(1)
	bad.PerTxnCapPaise = 999999
	rec, out = shi.do(http.MethodPost, "/v1/mandates", signViaPreview(t, shi, bad))
	if rec.Code != http.StatusUnprocessableEntity || out["error"] != "invalid_mandate" {
		t.Fatalf("invalid terms: %d %v", rec.Code, out)
	}

	rec, out = shi.do(http.MethodPost, "/v1/mandates", map[string]any{"id": "man_weekly01", "surprise": true})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d %v", rec.Code, out)
	}

	_, _ = shi.do(http.MethodPost, "/v1/mandates", signViaPreview(t, shi, weekly(1)))
	other := signViaPreview(t, shi, weekly(2))
	rec, out = shi.do(http.MethodPost, "/v1/mandates/man_other001/versions", other)
	if rec.Code != http.StatusBadRequest || out["error"] != "id_mismatch" {
		t.Fatalf("id mismatch: %d %v", rec.Code, out)
	}
	rec, out = shi.do(http.MethodPost, "/v1/mandates/man_weekly01/versions", signViaPreview(t, shi, weekly(3)))
	if rec.Code != http.StatusConflict || out["error"] != "version_conflict" {
		t.Fatalf("skipped version: %d %v", rec.Code, out)
	}
}

var intentStore *intents.MemStore

func TestIntentsOverHTTP(t *testing.T) {
	shi, agent := setup(t)
	pay := map[string]any{"mandate_id": "man_weekly01", "payee_vpa": "dairy@ybl", "category": "groceries",
		"amount_paise": 12000, "purpose": "milk", "idempotency_key": "order-42"}

	rec, out := agent.do(http.MethodPost, "/v1/intents", pay)
	if rec.Code != http.StatusCreated || out["state"] != "received" || rec.Header().Get("Idempotent-Replay") != "" {
		t.Fatalf("create: %d %v", rec.Code, out)
	}
	id := out["id"].(string)

	rec, out = agent.do(http.MethodPost, "/v1/intents", pay)
	if rec.Code != http.StatusOK || out["id"] != id || rec.Header().Get("Idempotent-Replay") != "true" {
		t.Fatalf("retry: %d %v", rec.Code, out)
	}

	pay["amount_paise"] = 99000
	rec, out = agent.do(http.MethodPost, "/v1/intents", pay)
	if rec.Code != http.StatusUnprocessableEntity || out["error"] != "idempotency_key_reused" {
		t.Fatalf("key reused: %d %v", rec.Code, out)
	}

	rec, out = agent.do(http.MethodGet, "/v1/intents/"+id, nil)
	if rec.Code != http.StatusOK || out["amount_paise"] != float64(12000) {
		t.Fatalf("get: %d %v", rec.Code, out)
	}
	rec, _ = agent.do(http.MethodGet, "/v1/intents/int_nope", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown: %d", rec.Code)
	}

	// Users do not start payments; agents do, under a mandate.
	rec, out = shi.do(http.MethodPost, "/v1/intents", pay)
	if rec.Code != http.StatusForbidden || out["error"] != "wrong_principal" {
		t.Fatalf("user paying directly: %d %v", rec.Code, out)
	}

	pay["mandate_id"], pay["idempotency_key"] = "man_unknown1", "order-43"
	rec, out = agent.do(http.MethodPost, "/v1/intents", pay)
	if rec.Code != http.StatusUnprocessableEntity || out["error"] != "mandate_not_found" {
		t.Fatalf("unknown mandate: %d %v", rec.Code, out)
	}
}
