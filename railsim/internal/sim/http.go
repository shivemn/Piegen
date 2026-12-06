package sim

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/shivemn/piegen/railsim/internal/tracing"
)

const maxBody = 64 << 10

// Handler serves the simulator's HTTP API:
//
//	POST /pay            start a payment (202, or 200 for a repeat of the same client_ref)
//	GET  /txn/{id}       a payment's current state
//	POST /refund         refund all or part of a successful payment (202, or 200 for a repeat)
//	GET  /refund/{id}    a refund's current state
//	POST /mandates       block funds for Reserve Pay (201, or 200 for a repeat)
//	GET  /mandates/{id}  a block's balance and status
//	POST /mandates/{id}/revoke  end a block and release what is left
//	GET|PUT|DELETE /admin/faults[/{payee}]  fault injection (only when an admin token is set)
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
		var req PayRequest
		if !decodeJSON(w, r, &req) {
			return
		}
		req.Trace = tracing.Traceparent(r.Context())
		txn, created, err := s.Pay(req)
		if err == nil {
			// The payment already exists; only the answer is late. A client
			// that gives up has still paid, and must find out by asking again.
			if d := s.FaultFor(req.PayeeVPA).responseDelay(); d > 0 {
				select {
				case <-time.After(d):
				case <-r.Context().Done():
					return
				}
			}
		}
		writeResult(w, txn, created, err)
	})

	s.adminRoutes(mux)

	mux.HandleFunc("POST /refund", func(w http.ResponseWriter, r *http.Request) {
		var req RefundRequest
		if !decodeJSON(w, r, &req) {
			return
		}
		rf, created, err := s.Refund(req)
		writeResult(w, rf, created, err)
	})

	mux.HandleFunc("POST /mandates", func(w http.ResponseWriter, r *http.Request) {
		var req MandateRequest
		if !decodeJSON(w, r, &req) {
			return
		}
		b, created, err := s.CreateMandate(req)
		if err == nil && created {
			writeJSON(w, http.StatusCreated, b) // blocking is immediate, not asynchronous
			return
		}
		writeResult(w, b, false, err)
	})

	mux.HandleFunc("GET /mandates/{id}", func(w http.ResponseWriter, r *http.Request) {
		b, ok := s.Mandate(r.PathValue("id"))
		if !ok {
			writeJSON(w, http.StatusNotFound, &Error{"NOT_FOUND", "no such mandate"})
			return
		}
		writeJSON(w, http.StatusOK, b)
	})

	mux.HandleFunc("POST /mandates/{id}/revoke", func(w http.ResponseWriter, r *http.Request) {
		b, err := s.RevokeMandate(r.PathValue("id"))
		if e, ok := AsError(err); ok && e.Code == CodeMandateNotFound {
			writeJSON(w, http.StatusNotFound, e)
			return
		}
		writeResult(w, b, false, err)
	})

	mux.HandleFunc("GET /refund/{id}", func(w http.ResponseWriter, r *http.Request) {
		rf, ok := s.RefundByID(r.PathValue("id"))
		if !ok {
			writeJSON(w, http.StatusNotFound, &Error{"NOT_FOUND", "no such refund"})
			return
		}
		writeJSON(w, http.StatusOK, rf)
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

func (s *Sim) adminRoutes(mux *http.ServeMux) {
	guard := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if s.opts.AdminToken == "" {
				writeJSON(w, http.StatusNotFound, &Error{"NOT_FOUND", "fault injection is switched off"})
				return
			}
			got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if subtle.ConstantTimeCompare([]byte(got), []byte(s.opts.AdminToken)) != 1 {
				writeJSON(w, http.StatusUnauthorized, &Error{"UNAUTHORIZED", "admin token required"})
				return
			}
			h(w, r)
		}
	}

	mux.HandleFunc("GET /admin/faults", guard(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, s.Faults())
	}))
	mux.HandleFunc("PUT /admin/faults/{payee}", guard(func(w http.ResponseWriter, r *http.Request) {
		var f Fault
		if !decodeJSON(w, r, &f) {
			return
		}
		payee := r.PathValue("payee")
		if err := s.SetFault(payee, f); err != nil {
			writeResult(w, nil, false, err)
			return
		}
		writeJSON(w, http.StatusOK, PayeeFault{Payee: payee, Fault: f})
	}))
	mux.HandleFunc("DELETE /admin/faults/{payee}", guard(func(w http.ResponseWriter, r *http.Request) {
		s.ClearFault(r.PathValue("payee"))
		w.WriteHeader(http.StatusNoContent)
	}))
}

// decodeJSON reads a strict JSON body into v, or writes the error and returns false.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		writeJSON(w, http.StatusUnsupportedMediaType, &Error{"BAD_REQUEST", "Content-Type must be application/json"})
		return false
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, &Error{"BAD_REQUEST", "body is not a valid request"})
		return false
	}
	return true
}

// writeResult answers 202 for a new object, 200 for a repeat, 422 for a refusal.
func writeResult(w http.ResponseWriter, v any, created bool, err error) {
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
	writeJSON(w, status, v)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
