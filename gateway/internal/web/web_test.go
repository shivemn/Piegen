package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPages(t *testing.T) {
	h := Handler()
	for path, want := range map[string]string{
		"/approve/int_abc": "text/html", "/push/pair": "text/html", "/sw.js": "javascript",
		"/static/approve.js": "javascript", "/static/pair.js": "javascript", "/static/app.css": "text/css",
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Content-Type"), want) {
			t.Errorf("%s: %d %s", path, w.Code, w.Header().Get("Content-Type"))
		}
		if !strings.Contains(w.Header().Get("Content-Security-Policy"), "default-src 'self'") {
			t.Errorf("%s: no CSP", path)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/sw.js", nil))
	if w.Header().Get("Service-Worker-Allowed") != "/" {
		t.Error("the service worker must be allowed the whole site")
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/static/../web.go", nil))
	if w.Code == http.StatusOK {
		t.Error("served a file outside static/")
	}
}

// No page may run inline script: the CSP would block it, and it is the
// usual way injected markup becomes code.
func TestNoInlineScript(t *testing.T) {
	for _, name := range []string{"static/approve.html", "static/pair.html"} {
		b, _ := files.ReadFile(name)
		if strings.Count(string(b), "<script") != strings.Count(string(b), "<script src=") {
			t.Errorf("%s has inline script", name)
		}
	}
}
