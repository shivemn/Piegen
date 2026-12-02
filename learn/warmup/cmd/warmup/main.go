// Command warmup runs the practice quote service on :8081.
//
//	go run ./cmd/warmup
//	curl "localhost:8081/quote?item=rice"
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/shivemn/piegen/learn/warmup"
)

func main() {
	merchants := []warmup.Merchant{
		warmup.FakeMerchant{ID: "kirana-mart", Delay: 40 * time.Millisecond, Prices: map[string]int64{"rice": 6200, "dal": 14500}},
		warmup.FakeMerchant{ID: "quickbasket", Delay: 90 * time.Millisecond, Prices: map[string]int64{"rice": 5900, "atta": 4800}},
		warmup.FakeMerchant{ID: "slow-store", Delay: 2 * time.Second, Prices: map[string]int64{"rice": 4000}},
	}

	srv := &http.Server{
		Addr:              ":8081",
		Handler:           warmup.NewHandler(merchants, 500*time.Millisecond),
		ReadHeaderTimeout: 5 * time.Second,
	}

	// Cancel ctx on Ctrl+C or SIGTERM, then shut down gracefully.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		slog.Info("listening", "addr", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("server stopped", "err", err)
			stop()
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("shutdown", "err", err)
	}
	slog.Info("stopped")
}
