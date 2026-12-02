package sim

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func do(t *testing.T, h http.Handler, method, path, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

func TestHTTPCreateAndFetchPayment(t *testing.T) {
	s := newTestSim(t, nil)
	h := s.Handler()

	body := `{"client_ref":"r1","payer_vpa":"user@piegen","payee_vpa":"dairy@ybl","amount_paise":12000,"note":"milk"}`
	rec, out := do(t, h, http.MethodPost, "/pay", body)
	if rec.Code != http.StatusAccepted || out["status"] != "PENDING" {
		t.Fatalf("create: %d %v", rec.Code, out)
	}
	id := out["id"].(string)

	rec, out = do(t, h, http.MethodPost, "/pay", body)
	if rec.Code != http.StatusOK || out["id"] != id {
		t.Fatalf("repeat should return the same txn with 200: %d %v", rec.Code, out)
	}

	s.WaitSettled(id, time.Second)
	rec, out = do(t, h, http.MethodGet, "/txn/"+id, "")
	if rec.Code != http.StatusOK || out["status"] != "SUCCESS" {
		t.Fatalf("fetch: %d %v", rec.Code, out)
	}
}

func TestHTTPErrors(t *testing.T) {
	h := newTestSim(t, nil).Handler()
	tests := []struct {
		name, method, path, body string
		status                   int
		code                     string
	}{
		{"unknown txn", http.MethodGet, "/txn/txn_nope", "", http.StatusNotFound, "NOT_FOUND"},
		{"bad json", http.MethodPost, "/pay", `{"client_ref":`, http.StatusBadRequest, "BAD_REQUEST"},
		{"unknown field", http.MethodPost, "/pay", `{"client_ref":"x","surprise":1}`, http.StatusBadRequest, "BAD_REQUEST"},
		{"unknown payee", http.MethodPost, "/pay", `{"client_ref":"x","payer_vpa":"user@piegen","payee_vpa":"refund@scam","amount_paise":100}`, http.StatusUnprocessableEntity, CodeUnknownPayee},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec, out := do(t, h, tt.method, tt.path, tt.body)
			if rec.Code != tt.status || out["code"] != tt.code {
				t.Fatalf("got %d %v", rec.Code, out)
			}
		})
	}

	r := httptest.NewRequest(http.MethodPost, "/pay", strings.NewReader(`{}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("missing content type: %d", rec.Code)
	}
}
