// Command piegen-redteam attacks a running stack and prints how many
// attacks the gateway stopped and how many honest purchases it stopped.
//
//	go run ./gateway/cmd/piegen-redteam                          all scenarios
//	go run ./gateway/cmd/piegen-redteam -only INJ                 the injection ones
//	go run ./gateway/cmd/piegen-redteam -agent agent/dist/src/run.js   include the shopping-agent scenarios
//	go run ./gateway/cmd/piegen-redteam -out redteam/results.md -json redteam/results.json
//
// Each scenario registers its own agent and signed mandate (straight into
// Postgres, as piegen-demo does), so scenarios don't affect each other.
// The exit code is 1 if any attack got through or any honest purchase was
// stopped.
package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/shivemn/piegen/gateway/internal/redteam"
)

func main() {
	e := &redteam.Env{}
	var dbURL, only, out, jsonOut string
	flag.StringVar(&e.Gateway, "gateway", envOr("PIEGEN_GATEWAY_URL", "http://localhost:8080"), "gateway URL")
	flag.StringVar(&dbURL, "db", envOr("PIEGEN_DATABASE_URL", "postgres://piegen:piegen@localhost:5432/piegen?sslmode=disable"), "Postgres URL")
	flag.StringVar(&e.Shops, "shops", envOr("PIEGEN_SHOPS_URL", "http://localhost:8090"), "simulator URL, for the shopping-agent scenarios")
	flag.StringVar(&e.AgentRunner, "agent", "", "the built shopping agent (agent/dist/src/run.js); without it those scenarios are skipped")
	flag.StringVar(&e.AgentModel, "agent-model", "scripted", `the shopping agent's model: "scripted" (the naive agent) or an OpenRouter model`)
	flag.StringVar(&only, "only", "", "run only scenario ids starting with this, e.g. INJ")
	flag.StringVar(&out, "out", "", "also write the results as Markdown to this file")
	flag.StringVar(&jsonOut, "json", "", "also write the results as JSON to this file")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	db, err := sql.Open("pgx", dbURL)
	if err == nil {
		err = db.PingContext(ctx)
	}
	if err != nil {
		fail(fmt.Errorf("Postgres at %s: %w", dbURL, err))
	}
	defer db.Close()
	e.DB = db
	if err := e.Setup(ctx); err != nil {
		fail(err)
	}

	start := time.Now()
	rows, err := redteam.Run(ctx, e, only, os.Stderr)
	if err != nil {
		fail(err)
	}
	score := redteam.ScoreRows(rows)
	var md bytes.Buffer
	model := e.AgentModel
	if e.AgentRunner == "" {
		model = "not run"
	}
	redteam.Markdown(&md, rows, score, start, model)
	fmt.Println()
	fmt.Print(md.String())
	if out != "" {
		if err := os.WriteFile(out, md.Bytes(), 0o644); err != nil {
			fail(err)
		}
	}
	if jsonOut != "" {
		b, _ := json.MarshalIndent(map[string]any{"run_at": start.UTC(), "agent_model": model, "score": score, "rows": rows}, "", "  ")
		if err := os.WriteFile(jsonOut, append(b, '\n'), 0o644); err != nil {
			fail(err)
		}
	}
	if score.Blocked < score.Attacks || score.FalseBlocked > 0 {
		os.Exit(1)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "piegen-redteam:", err)
	os.Exit(2)
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
