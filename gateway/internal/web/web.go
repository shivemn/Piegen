// Package web serves the few pages browsers need before the dashboard
// exists: the approval page a notification opens, the pairing page that
// subscribes a phone, and the service worker that shows the notifications.
package web

import (
	"embed"
	"io/fs"
	"net/http"
)

//go:embed static
var files embed.FS

// The pages load nothing from elsewhere and run no inline script.
const csp = "default-src 'self'; img-src 'self' data:; base-uri 'none'; frame-ancestors 'none'; form-action 'none'"

// Handler serves:
//
//	GET /approve/{id}   the approval page (token in the URL fragment)
//	GET /push/pair      the pairing page (code in the URL fragment)
//	GET /sw.js          the service worker, scoped to the whole site
//	GET /static/...     their scripts and styles
func Handler() http.Handler {
	static, _ := fs.Sub(files, "static")
	mux := http.NewServeMux()
	page := func(name string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			secure(w)
			w.Header().Set("Cache-Control", "no-store")
			http.ServeFileFS(w, r, static, name)
		}
	}
	mux.HandleFunc("GET /approve/{id}", page("approve.html"))
	mux.HandleFunc("GET /push/pair", page("pair.html"))
	mux.HandleFunc("GET /sw.js", func(w http.ResponseWriter, r *http.Request) {
		secure(w)
		w.Header().Set("Service-Worker-Allowed", "/")
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFileFS(w, r, static, "sw.js")
	})
	assets := http.StripPrefix("/static/", http.FileServerFS(static))
	mux.Handle("GET /static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secure(w)
		w.Header().Set("Cache-Control", "no-cache")
		assets.ServeHTTP(w, r)
	}))
	return mux
}

func secure(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Security-Policy", csp)
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
}
