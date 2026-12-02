package warmup

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestQuoteHandler(t *testing.T) {
	merchants := []Merchant{
		FakeMerchant{ID: "a", Delay: 5 * time.Millisecond, Prices: map[string]int64{"rice": 6200}},
		FakeMerchant{ID: "b", Delay: 5 * time.Millisecond, Prices: map[string]int64{"rice": 5900}},
		FakeMerchant{ID: "slow", Delay: time.Second, Prices: map[string]int64{"rice": 100}},
	}
	h := NewHandler(merchants, 50*time.Millisecond)

	tests := []struct {
		name       string
		method     string
		url        string
		wantStatus int
		check      func(t *testing.T, body quoteResponse)
	}{
		{
			name: "best offer and the timed-out merchant", method: http.MethodGet, url: "/quote?item=rice",
			wantStatus: http.StatusOK,
			check: func(t *testing.T, b quoteResponse) {
				if b.Best == nil || b.Best.Merchant != "b" || b.Best.Paise != 5900 {
					t.Errorf("best = %+v", b.Best)
				}
				if b.Failures["slow"] != "timeout" {
					t.Errorf("failures = %v", b.Failures)
				}
			},
		},
		{
			name: "unknown item", method: http.MethodGet, url: "/quote?item=saffron",
			wantStatus: http.StatusNotFound,
			check: func(t *testing.T, b quoteResponse) {
				if b.Failures["a"] != "not_stocked" {
					t.Errorf("failures = %v", b.Failures)
				}
			},
		},
		{name: "missing item", method: http.MethodGet, url: "/quote", wantStatus: http.StatusBadRequest},
		{name: "wrong method", method: http.MethodPost, url: "/quote?item=rice", wantStatus: http.StatusMethodNotAllowed},
		{name: "health", method: http.MethodGet, url: "/healthz", wantStatus: http.StatusNoContent},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(tt.method, tt.url, nil))

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tt.wantStatus, rec.Body)
			}
			if tt.check != nil {
				var b quoteResponse
				if err := json.NewDecoder(rec.Body).Decode(&b); err != nil {
					t.Fatal(err)
				}
				tt.check(t, b)
			}
		})
	}
}
