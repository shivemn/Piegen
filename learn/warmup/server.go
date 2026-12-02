package warmup

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

type quoteResponse struct {
	Item     string            `json:"item"`
	Best     *Offer            `json:"best,omitempty"`
	Offers   []Offer           `json:"offers"`
	Failures map[string]string `json:"failures,omitempty"`
}

// NewHandler serves GET /quote?item=<name>. Each request gets its own
// deadline, derived from the client's request context, so a client that
// disconnects also cancels the merchant calls.
func NewHandler(merchants []Merchant, timeout time.Duration) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("GET /quote", func(w http.ResponseWriter, r *http.Request) {
		item := r.URL.Query().Get("item")
		if item == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "item is required"})
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()

		res, err := BestOffer(ctx, item, merchants)
		body := quoteResponse{Item: item, Best: res.Best, Offers: res.Offers}
		if body.Offers == nil {
			body.Offers = []Offer{}
		}
		if len(res.Failures) > 0 {
			body.Failures = make(map[string]string, len(res.Failures))
			for _, f := range res.Failures {
				body.Failures[f.Merchant] = reason(f.Err)
			}
		}

		switch {
		case errors.Is(err, ErrNoOffers):
			writeJSON(w, http.StatusNotFound, body)
		case err != nil:
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		default:
			writeJSON(w, http.StatusOK, body)
		}
	})

	return mux
}

// reason turns an error into a short, stable code for the response.
func reason(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, ErrNotStocked):
		return "not_stocked"
	default:
		return "error"
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
