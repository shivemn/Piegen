package api

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/shivemn/piegen/gateway/internal/auth"
	"github.com/shivemn/piegen/gateway/internal/demo"
)

// demoRoutes are the public demo's: what it offers, a sandbox for a new
// visitor (unsigned: the visitor has no account yet), and an agent run
// (signed by the sandbox's user).
func demoRoutes(mux *http.ServeMux, d Deps, user func(http.HandlerFunc) http.Handler) {
	mux.HandleFunc("GET /v1/demo", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"scenarios": demo.Scenarios, "shops_url": d.Demo.ShopsURL})
	})
	mux.HandleFunc("POST /v1/demo/sandboxes", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			PublicKey string `json:"public_key"`
		}
		if err := decodeOne(json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)), &in); err != nil {
			writeJSON(w, http.StatusBadRequest, errBody("bad_request", "send {\"public_key\": \"<base64>\"}"))
			return
		}
		pub, err := base64.StdEncoding.DecodeString(in.PublicKey)
		if err != nil {
			writeDemoErr(w, demo.ErrBadKey)
			return
		}
		sb, err := d.Demo.CreateSandbox(r.Context(), d.Demo.ClientIP(r), pub)
		if err != nil {
			writeDemoErr(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, sb)
	})
	mux.Handle("POST /v1/demo/runs", user(func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.FromContext(r.Context())
		var in struct {
			Scenario string `json:"scenario"`
		}
		if err := decodeOne(json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)), &in); err != nil {
			writeDemoErr(w, demo.ErrScenario)
			return
		}
		run, err := d.Demo.RunAgent(r.Context(), d.Demo.ClientIP(r), p.ID, in.Scenario)
		if err != nil {
			writeDemoErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, run)
	}))
}

func writeDemoErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, demo.ErrLimited):
		w.Header().Set("Retry-After", "3600")
		writeJSON(w, http.StatusTooManyRequests, errBody("rate_limited", err.Error()))
	case errors.Is(err, demo.ErrNotSandbox):
		writeJSON(w, http.StatusForbidden, errBody("not_a_sandbox", err.Error()))
	case errors.Is(err, demo.ErrBadKey), errors.Is(err, demo.ErrScenario):
		writeJSON(w, http.StatusBadRequest, errBody("bad_request", err.Error()))
	default:
		writeErr(w, err)
	}
}
