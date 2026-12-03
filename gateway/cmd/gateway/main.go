// Command gateway runs Piegen's payment gateway.
//
// Environment:
//
//	PIEGEN_GATEWAY_ADDR   listen address (default :8080)
//	PIEGEN_DATABASE_URL   Postgres URL; without it the gateway serves only /healthz
//	PIEGEN_MIGRATE        "false" to skip applying migrations at start (default true)
package main

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/shivemn/piegen/gateway/db"
	"github.com/shivemn/piegen/gateway/internal/api"
	"github.com/shivemn/piegen/gateway/internal/auth"
	"github.com/shivemn/piegen/gateway/internal/intents"
	"github.com/shivemn/piegen/gateway/internal/mandates"
	"github.com/shivemn/piegen/gateway/internal/migrate"
	"github.com/shivemn/piegen/gateway/internal/server"
	"github.com/shivemn/piegen/gateway/internal/store"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(log)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, log); err != nil {
		log.Error("gateway stopped", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, log *slog.Logger) error {
	addr := os.Getenv("PIEGEN_GATEWAY_ADDR")
	if addr == "" {
		addr = ":8080"
	}

	var apiHandler http.Handler
	if url := os.Getenv("PIEGEN_DATABASE_URL"); url != "" {
		conn, err := openDB(ctx, url)
		if err != nil {
			return err
		}
		defer conn.Close()

		if os.Getenv("PIEGEN_MIGRATE") != "false" {
			ms, err := migrate.ParseMigrations(db.Migrations, "migrations")
			if err != nil {
				return err
			}
			applied, err := migrate.Migrate(ctx, conn, ms)
			if err != nil {
				return err
			}
			log.Info("migrations applied", "versions", applied)
		}

		apiHandler = api.Handler(api.Deps{
			// In-memory nonces are right for one instance; Redis replaces them in task 16.
			Verifier: &auth.Verifier{Keys: store.Keys{DB: conn}, Nonces: &auth.MemoryNonces{}},
			Mandates: &mandates.Service{Store: store.Mandates{DB: conn}},
			Intents:  &intents.Service{Store: store.Intents{DB: conn}},
		})
	} else {
		log.Warn("PIEGEN_DATABASE_URL is not set: serving /healthz only")
	}

	return server.Run(ctx, addr, server.Routes(apiHandler), 10*time.Second, log)
}

// openDB connects and waits up to 30 s for Postgres, which may still be
// starting when the gateway does (docker compose, Render).
func openDB(ctx context.Context, url string) (*sql.DB, error) {
	conn, err := sql.Open("pgx", url)
	if err != nil {
		return nil, err
	}
	conn.SetMaxOpenConns(20)
	conn.SetConnMaxIdleTime(5 * time.Minute)

	deadline := time.Now().Add(30 * time.Second)
	for {
		pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		err = conn.PingContext(pingCtx)
		cancel()
		if err == nil {
			return conn, nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			conn.Close()
			return nil, fmt.Errorf("database unreachable: %w", err)
		}
		time.Sleep(time.Second)
	}
}
