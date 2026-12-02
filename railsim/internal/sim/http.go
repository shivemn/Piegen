package sim

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

const maxBody = 64 << 10

// Handler serves the simulator's HTTP API:
//
//	POST /pay            start a payment (202, or 200 for a repeat of the same client_ref)
//	GET  /txn/{id}       a payment's current state
//	GET  /payees         registered payees
//	GET  /healthz        health check
func (s *Sim) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "service": "railsim"})
	})

	mux.HandleFunc("GET /payees", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, s.Payees())
	})

	mux.HandleFunc("POST /pay", func(w http.ResponseWriter, r *http.Request) {
		if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			writeJSON(w, http.StatusUnsupportedMediaType, &Error{"BAD_REQUEST", "Content-Type must be application/json"})
			return
		}
		var req PayRequest
		dec := json.NewDecoder(io.LimitReader(r.Body, maxBody))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, &Error{"BAD_REQUEST", "body is not a valid payment request"})
			return
		}

		txn, created, err := s.Pay(req)
		if e, ok := AsError(err); ok {
			writeJSON(w, http.StatusUnprocessableEntity, e)
			return
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, &Error{"INTERNAL", "unexpected error"})
			return
		}
		status := http.StatusOK
		if created {
			status = http.StatusAccepted
		}
		writeJSON(w, status, txn)
	})

	mux.HandleFunc("GET /txn/{id}", func(w http.ResponseWriter, r *http.Request) {
		txn, ok := s.Txn(r.PathValue("id"))
		if !ok {
			writeJSON(w, http.StatusNotFound, &Error{"NOT_FOUND", "no such transaction"})
			return
		}
		writeJSON(w, http.StatusOK, txn)
	})

	return mux
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
