// Package server wires the gateway's HTTP routes and runs them with a
// graceful shutdown. Routes are added task by task; for now it serves health.
package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"
)

// Version is set at build time with -ldflags "-X .../server.Version=...".
var Version = "dev"

// Routes returns the gateway's HTTP handler: health checks, plus the /v1 API
// when api is not nil.
func Routes(api http.Handler, pages ...http.Handler) http.Handler {
	mux := http.NewServeMux()
	if api != nil {
		mux.Handle("/v1/", api)
	}
	for _, p := range pages { // the browser pages: approval, pairing, service worker
		for _, prefix := range []string{"/approve/", "/push/", "/sw.js", "/static/"} {
			mux.Handle(prefix, p)
		}
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","service":"gateway","version":"` + Version + `"}`))
	})
	return mux
}

// Run serves h on addr until ctx is cancelled, then drains in-flight
// requests for up to grace before returning.
func Run(ctx context.Context, addr string, h http.Handler, grace time.Duration, log *slog.Logger) error {
	srv := &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errc := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", addr, "version", Version)
		errc <- srv.ListenAndServe()
	}()

	select {
	case err := <-errc:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	log.Info("shutting down", "grace", grace)
	return srv.Shutdown(shutdownCtx)
}
