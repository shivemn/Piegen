// Package api serves the gateway's /v1 HTTP API.
package api

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/shivemn/piegen/gateway/internal/auth"
	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/intents"
	"github.com/shivemn/piegen/gateway/internal/mandates"
)

// Deps are the services behind the API.
type Deps struct {
	Verifier *auth.Verifier
	Mandates *mandates.Service
	Intents  *intents.Service
}

// Handler returns the /v1 routes. Every route requires a signed request.
//
//	POST /v1/mandates/preview         user  bytes to sign for these terms
//	POST /v1/mandates                 user  create v1 (signed)
//	GET  /v1/mandates/{id}            user  latest version
//	POST /v1/mandates/{id}/versions   user  replace with a new signed version
//	POST /v1/mandates/{id}/revoke     user  end the active version
//	POST /v1/intents                  agent start a payment (201, or 200 for a retry)
//	GET  /v1/intents/{id}             agent a payment's state
func Handler(d Deps) http.Handler {
	mux := http.NewServeMux()
	user := func(h http.HandlerFunc) http.Handler { return d.Verifier.Require(auth.KindUser, h) }
	agent := func(h http.HandlerFunc) http.Handler { return d.Verifier.Require(auth.KindAgent, h) }

	mux.Handle("POST /v1/intents", agent(func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.FromContext(r.Context())
		var req intents.Request
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, errBody("bad_request", "body is not a valid payment request"))
			return
		}
		rec, created, err := d.Intents.Create(r.Context(), p.ID, req)
		if err != nil {
			writeErr(w, err)
			return
		}
		status := http.StatusCreated
		if !created {
			status = http.StatusOK
			w.Header().Set("Idempotent-Replay", "true")
		}
		writeJSON(w, status, intentToJSON(rec))
	}))

	mux.Handle("GET /v1/intents/{id}", agent(func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.FromContext(r.Context())
		rec, err := d.Intents.Get(r.Context(), p.ID, r.PathValue("id"))
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, intentToJSON(rec))
	}))

	mux.Handle("POST /v1/mandates/preview", user(func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.FromContext(r.Context())
		m, ok := decodeMandate(w, r)
		if !ok {
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{
			"signing_bytes": base64.StdEncoding.EncodeToString(mandates.SigningBytes(p.ID, m)),
		})
	}))

	mux.Handle("POST /v1/mandates", user(func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.FromContext(r.Context())
		m, ok := decodeMandate(w, r)
		if !ok {
			return
		}
		created, err := d.Mandates.Create(r.Context(), p.ID, m)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, toJSON(created))
	}))

	mux.Handle("GET /v1/mandates/{id}", user(func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.FromContext(r.Context())
		m, err := d.Mandates.Get(r.Context(), p.ID, r.PathValue("id"))
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, toJSON(m))
	}))

	mux.Handle("POST /v1/mandates/{id}/versions", user(func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.FromContext(r.Context())
		m, ok := decodeMandate(w, r)
		if !ok {
			return
		}
		if m.ID != r.PathValue("id") {
			writeJSON(w, http.StatusBadRequest, errBody("id_mismatch", "the body's id must match the URL"))
			return
		}
		next, err := d.Mandates.NewVersion(r.Context(), p.ID, m)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, toJSON(next))
	}))

	mux.Handle("POST /v1/mandates/{id}/revoke", user(func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.FromContext(r.Context())
		m, err := d.Mandates.Revoke(r.Context(), p.ID, r.PathValue("id"))
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, toJSON(m))
	}))

	return mux
}

// MandateJSON is the wire form of a mandate. Money is in paise.
type MandateJSON struct {
	ID                     string    `json:"id"`
	Version                int       `json:"version"`
	UserID                 string    `json:"user_id,omitempty"` // set by the server from the signer
	AgentID                string    `json:"agent_id"`
	Purpose                string    `json:"purpose"`
	TotalCapPaise          int64     `json:"total_cap_paise"`
	PerTxnCapPaise         int64     `json:"per_txn_cap_paise"`
	ApprovalThresholdPaise int64     `json:"approval_threshold_paise"`
	AllowedPayees          []string  `json:"allowed_payees"`
	AllowedCategories      []string  `json:"allowed_categories"`
	ValidFrom              time.Time `json:"valid_from"`
	ValidUntil             time.Time `json:"valid_until"`
	Signature              string    `json:"signature,omitempty"` // base64 Ed25519 over the signing bytes
	Status                 string    `json:"status,omitempty"`
}

func toJSON(m domain.Mandate) MandateJSON {
	return MandateJSON{
		ID: m.ID, Version: m.Version, UserID: m.UserID, AgentID: m.AgentID, Purpose: m.Purpose,
		TotalCapPaise: int64(m.TotalCap), PerTxnCapPaise: int64(m.PerTxnCap), ApprovalThresholdPaise: int64(m.ApprovalThreshold),
		AllowedPayees: nonNil(m.AllowedPayees), AllowedCategories: nonNil(m.AllowedCategories),
		ValidFrom: m.ValidFrom.UTC(), ValidUntil: m.ValidUntil.UTC(),
		Signature: base64.StdEncoding.EncodeToString(m.Signature), Status: string(m.Status),
	}
}

func decodeMandate(w http.ResponseWriter, r *http.Request) (domain.Mandate, bool) {
	var j MandateJSON
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&j); err != nil {
		writeJSON(w, http.StatusBadRequest, errBody("bad_request", "body is not a valid mandate"))
		return domain.Mandate{}, false
	}
	sig, err := base64.StdEncoding.DecodeString(j.Signature)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errBody("bad_request", "signature must be base64"))
		return domain.Mandate{}, false
	}
	return domain.Mandate{
		ID: j.ID, Version: j.Version, AgentID: j.AgentID, Purpose: j.Purpose,
		TotalCap: domain.Money(j.TotalCapPaise), PerTxnCap: domain.Money(j.PerTxnCapPaise),
		ApprovalThreshold: domain.Money(j.ApprovalThresholdPaise),
		AllowedPayees:     j.AllowedPayees, AllowedCategories: j.AllowedCategories,
		ValidFrom: j.ValidFrom, ValidUntil: j.ValidUntil, Signature: sig,
	}, true
}

// IntentJSON is the wire form of a payment intent.
type IntentJSON struct {
	ID             string    `json:"id"`
	State          string    `json:"state"`
	MandateID      string    `json:"mandate_id"`
	MandateVersion int       `json:"mandate_version"`
	PayeeVPA       string    `json:"payee_vpa"`
	Category       string    `json:"category"`
	AmountPaise    int64     `json:"amount_paise"`
	Purpose        string    `json:"purpose"`
	IdempotencyKey string    `json:"idempotency_key"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

func intentToJSON(r intents.Record) IntentJSON {
	return IntentJSON{
		ID: r.ID, State: string(r.State), MandateID: r.MandateID, MandateVersion: r.MandateVersion,
		PayeeVPA: r.PayeeVPA, Category: r.Category, AmountPaise: int64(r.Amount), Purpose: r.Purpose,
		IdempotencyKey: r.IdempotencyKey, CreatedAt: r.CreatedAt.UTC(), UpdatedAt: r.UpdatedAt.UTC(),
	}
}

// writeErr maps service errors to HTTP answers with stable codes.
func writeErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrInvalidIntent):
		writeJSON(w, http.StatusUnprocessableEntity, errBody("invalid_intent", err.Error()))
	case errors.Is(err, intents.ErrKeyReused):
		writeJSON(w, http.StatusUnprocessableEntity, errBody("idempotency_key_reused", err.Error()))
	case errors.Is(err, intents.ErrMandateNotFound):
		writeJSON(w, http.StatusUnprocessableEntity, errBody("mandate_not_found", err.Error()))
	case errors.Is(err, intents.ErrNotFound):
		writeJSON(w, http.StatusNotFound, errBody("not_found", "no such payment"))
	case errors.Is(err, domain.ErrInvalidMandate):
		writeJSON(w, http.StatusUnprocessableEntity, errBody("invalid_mandate", err.Error()))
	case errors.Is(err, mandates.ErrBadSignature):
		writeJSON(w, http.StatusUnprocessableEntity, errBody("bad_mandate_signature", err.Error()))
	case errors.Is(err, mandates.ErrUnknownAgent):
		writeJSON(w, http.StatusUnprocessableEntity, errBody("unknown_agent", err.Error()))
	case errors.Is(err, mandates.ErrNotFound):
		writeJSON(w, http.StatusNotFound, errBody("not_found", "no such mandate"))
	case errors.Is(err, mandates.ErrVersion):
		writeJSON(w, http.StatusConflict, errBody("version_conflict", err.Error()))
	case errors.Is(err, mandates.ErrNotActive):
		writeJSON(w, http.StatusConflict, errBody("not_active", err.Error()))
	default:
		writeJSON(w, http.StatusInternalServerError, errBody("internal", "unexpected error"))
	}
}

func errBody(code, msg string) map[string]string {
	return map[string]string{"error": code, "message": msg}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
