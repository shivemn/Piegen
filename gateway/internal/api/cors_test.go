package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCORS(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) })
	h := cors([]string{"https://piegen.pages.dev/", "http://localhost:5173"}, next)

	do := func(method, origin string, hdr map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/v1/users/me", nil)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	pre := do(http.MethodOptions, "https://piegen.pages.dev", map[string]string{
		"Access-Control-Request-Method": "POST", "Access-Control-Request-Private-Network": "true"})
	if pre.Code != http.StatusNoContent || pre.Header().Get("Access-Control-Allow-Origin") != "https://piegen.pages.dev" ||
		pre.Header().Get("Access-Control-Allow-Headers") != "Content-Type, Last-Event-ID, Piegen-Key-Id, Piegen-Timestamp, Piegen-Nonce, Piegen-Signature" ||
		pre.Header().Get("Access-Control-Allow-Private-Network") != "true" {
		t.Fatalf("preflight: %d %v", pre.Code, pre.Header())
	}
	if got := do(http.MethodGet, "http://localhost:5173", nil); got.Code != http.StatusTeapot ||
		got.Header().Get("Access-Control-Allow-Origin") != "http://localhost:5173" || got.Header().Get("Vary") != "Origin" {
		t.Fatalf("simple: %d %v", got.Code, got.Header())
	}
	for _, origin := range []string{"https://evil.example", ""} {
		got := do(http.MethodOptions, origin, map[string]string{"Access-Control-Request-Method": "POST"})
		if got.Header().Get("Access-Control-Allow-Origin") != "" || got.Code != http.StatusTeapot {
			t.Fatalf("%q got CORS: %d %v", origin, got.Code, got.Header())
		}
	}
	if cors(nil, next) == nil {
		t.Fatal("no origins should pass through")
	}
}
