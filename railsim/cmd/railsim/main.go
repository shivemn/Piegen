// Command railsim runs the UPI simulator.
//
// Environment:
//
//	PIEGEN_RAILSIM_ADDR          listen address (default :8090)
//	PIEGEN_RAILSIM_SETTLE_DELAY  how long payments stay PENDING (default 300ms)
//	PIEGEN_WEBHOOK_URL           where settled payments are posted (optional)
//	PIEGEN_WEBHOOK_SECRET        HMAC secret for webhook signatures (required with the URL)
//	PIEGEN_RAILSIM_ADMIN_TOKEN   enables /admin/faults (fault injection); keep it secret in public demos
//	PIEGEN_RAILSIM_PAYER_BALANCE the demo payer's (user@piegen) balance in rupees (default 100000)
//	PORT                         listen on this port when PIEGEN_RAILSIM_ADDR is unset (hosting platforms set it)
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/shivemn/piegen/railsim/internal/logging"
	"github.com/shivemn/piegen/railsim/internal/shops"
	"github.com/shivemn/piegen/railsim/internal/sim"
	"github.com/shivemn/piegen/railsim/internal/tracing"
)

func main() {
	log := logging.New(os.Stdout, os.Getenv("PIEGEN_WEBHOOK_SECRET"), os.Getenv("PIEGEN_RAILSIM_ADMIN_TOKEN"))
	slog.SetDefault(log)

	addr := env("PIEGEN_RAILSIM_ADDR", "")
	if addr == "" && os.Getenv("PORT") != "" {
		addr = ":" + os.Getenv("PORT")
	}
	if addr == "" {
		addr = ":8090"
	}
	delay, err := time.ParseDuration(env("PIEGEN_RAILSIM_SETTLE_DELAY", "300ms"))
	if err != nil {
		log.Error("bad PIEGEN_RAILSIM_SETTLE_DELAY", "err", err)
		os.Exit(2)
	}

	tracer := tracing.FromEnv("piegen-railsim", tracing.WithLogger(log))

	var sender *sim.WebhookSender
	var notifier sim.Notifier
	if url := os.Getenv("PIEGEN_WEBHOOK_URL"); url != "" {
		secret := os.Getenv("PIEGEN_WEBHOOK_SECRET")
		if len(secret) < 16 {
			log.Error("PIEGEN_WEBHOOK_SECRET must be at least 16 characters when a webhook URL is set")
			os.Exit(2)
		}
		sender = &sim.WebhookSender{URL: url, Secret: []byte(secret), Client: &http.Client{Timeout: 5 * time.Second}, Log: log, Tracer: tracer}
		notifier = sender
	}

	adminToken := os.Getenv("PIEGEN_RAILSIM_ADMIN_TOKEN")
	if adminToken != "" && len(adminToken) < 16 {
		log.Error("PIEGEN_RAILSIM_ADMIN_TOKEN must be at least 16 characters")
		os.Exit(2)
	}

	s := sim.New(sim.Options{SettleDelay: delay, Notifier: notifier, AdminToken: adminToken, Tracer: tracer})
	s.Seed()
	if v := os.Getenv("PIEGEN_RAILSIM_PAYER_BALANCE"); v != "" {
		rupees, err := strconv.ParseInt(v, 10, 64)
		if err != nil || rupees < 0 || rupees > 1_000_000_000 {
			log.Error("PIEGEN_RAILSIM_PAYER_BALANCE: want whole rupees", "got", v)
			os.Exit(2)
		}
		_ = s.SetBalance("user@piegen", rupees*100)
	}

	mux := http.NewServeMux()
	mux.Handle("/shops/", shops.Handler()) // the demo merchants' sites
	mux.Handle("/", s.Handler())
	srv := &http.Server{Addr: addr, Handler: tracer.Middleware(mux), ReadHeaderTimeout: 5 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		log.Info("listening", "addr", addr, "settle_delay", delay.String(), "webhooks", notifier != nil, "fault_injection", adminToken != "")
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("railsim stopped", "err", err)
			stop()
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	defer func() { _ = tracer.Shutdown(shutdownCtx) }()
	s.Close()
	if sender != nil {
		sender.Close()
	}
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
