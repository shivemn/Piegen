// Command gateway runs Piegen's payment gateway.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/shivemn/piegen/gateway/internal/server"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	addr := os.Getenv("PIEGEN_GATEWAY_ADDR")
	if addr == "" {
		addr = ":8080"
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := server.Run(ctx, addr, server.Routes(), 10*time.Second, log); err != nil {
		log.Error("gateway stopped", "err", err)
		os.Exit(1)
	}
}
