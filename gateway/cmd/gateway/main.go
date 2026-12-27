// Command gateway runs Piegen's payment gateway.
//
// Environment:
//
//	PIEGEN_GATEWAY_ADDR   listen address (default :8080)
//	PIEGEN_DATABASE_URL   Postgres URL; without it the gateway serves only /healthz
//	PIEGEN_REDIS_URL      Redis or Valkey URL (budgets, rate limits, nonces); required with a database
//	PIEGEN_RAIL_URL       the UPI simulator's URL; without it, authorised payments are not sent
//	PIEGEN_WEBHOOK_SECRET HMAC secret the simulator signs webhooks with (required with PIEGEN_RAIL_URL)
//	PIEGEN_PAYER_VPA      the account payments leave from (default user@piegen, the simulator's demo payer)
//	PIEGEN_RAZORPAY_KEY_ID, PIEGEN_RAZORPAY_KEY_SECRET  Razorpay test-mode keys: pay PIEGEN_RAZORPAY_MERCHANTS over Razorpay
//	PIEGEN_RAZORPAY_MERCHANTS  the payees Razorpay serves, as vpa|name|category;... (default grocer@okaxis|Kirana Mart|groceries)
//	PIEGEN_RAZORPAY_FLOW  checkout (default: pay Payment Links in headless Chrome; needs Chrome or Edge, or
//	                      PIEGEN_CHROME) | s2s (the server-to-server API, which Razorpay enables on request)
//	PIEGEN_RAZORPAY_WEBHOOK_SECRET  the secret of the webhook pointed at /v1/rail/razorpay/webhooks (optional: without
//	                      it, Razorpay results are read by polling)
//	PIEGEN_RECEIPT_KEY    base64 Ed25519 seed that signs receipts (piegen-keygen's private_seed);
//	                      without it a throwaway key is used and old receipts stop verifying on restart
//	PIEGEN_APPROVAL_TTL   how long a parked payment waits for its user (default 10m; under the 15m budget hold)
//	PIEGEN_PUBLIC_URL     where browsers reach the gateway, for approval links (default http://localhost:8080)
//	PIEGEN_VAPID_PRIVATE_KEY  web push key (piegen-keygen -vapid); without it a throwaway key is used
//	                      and paired browsers stop getting pushes after a restart
//	PIEGEN_VAPID_SUBJECT  contact the push services can reach (default https://github.com/shivemn/piegen)
//	PIEGEN_STEP_UP_ABOVE  approving a payment above this many rupees needs the user's PIN (default 5000; 0 never)
//	PIEGEN_RATE_LIMIT     payments one agent may attempt a minute (default 5)
//	PIEGEN_DEMO           on: the public demo (sandboxes, the demo agent, per-IP limits, a nightly wipe)
//	PIEGEN_DEMO_SECRET    32+ characters; the demo agents' keys derive from it
//	PIEGEN_DEMO_SHOPS_URL the simulator's public URL, for the demo agent's shopping
//	PIEGEN_CLIENT_IP_HEADER  the proxy header with the visitor's IP (for example True-Client-IP); default: the connection
//	PIEGEN_APPROVALS_PER_HOUR  approval requests one agent may make in an hour before it is suspended (default 5)
//	PIEGEN_RISK_SCORER    model (default) | rules | none | fixed:<0-100> (a stub for demos and tests)
//	PIEGEN_PAYEE_RISK     off (default) | static:<path to JSON of VPA -> risk> | detektive:<address> (planned)
//	PIEGEN_DASHBOARD_ORIGINS  comma-separated origins the dashboard is served from (default: the local dev and preview servers)
//	PIEGEN_RECENT_WINDOW  how far back a payment's recent payments count against split payments and loops (default 10m)
//	PIEGEN_UNDO_WINDOW    how long a payment can be undone after its decision (default 168h, a week)
//	PIEGEN_DRILL_EVERY    how often the refund drill pays ₹1 to drill@piegen and refunds it (default 168h; "off")
//	PIEGEN_RECONCILE_EVERY how often the reconciler runs (default 1m; "off" to disable)
//	PIEGEN_MIGRATE        "false" to skip applying migrations at start (default true)
package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/redis/go-redis/v9"

	"github.com/shivemn/piegen/gateway/db"
	"github.com/shivemn/piegen/gateway/internal/api"
	"github.com/shivemn/piegen/gateway/internal/approvals"
	"github.com/shivemn/piegen/gateway/internal/auth"
	"github.com/shivemn/piegen/gateway/internal/budget"
	"github.com/shivemn/piegen/gateway/internal/demo"
	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/fatigue"
	"github.com/shivemn/piegen/gateway/internal/intents"
	"github.com/shivemn/piegen/gateway/internal/logging"
	"github.com/shivemn/piegen/gateway/internal/mandates"
	"github.com/shivemn/piegen/gateway/internal/merchants"
	"github.com/shivemn/piegen/gateway/internal/metrics"
	"github.com/shivemn/piegen/gateway/internal/migrate"
	"github.com/shivemn/piegen/gateway/internal/payments"
	"github.com/shivemn/piegen/gateway/internal/pipeline"
	"github.com/shivemn/piegen/gateway/internal/policy"
	"github.com/shivemn/piegen/gateway/internal/push"
	"github.com/shivemn/piegen/gateway/internal/rail"
	"github.com/shivemn/piegen/gateway/internal/rail/railsim"
	"github.com/shivemn/piegen/gateway/internal/rail/razorpay"
	"github.com/shivemn/piegen/gateway/internal/rail/razorpay/checkout"
	"github.com/shivemn/piegen/gateway/internal/receipt"
	"github.com/shivemn/piegen/gateway/internal/reconcile"
	"github.com/shivemn/piegen/gateway/internal/reversal"
	"github.com/shivemn/piegen/gateway/internal/risk"
	"github.com/shivemn/piegen/gateway/internal/server"
	"github.com/shivemn/piegen/gateway/internal/stepup"
	"github.com/shivemn/piegen/gateway/internal/store"
	"github.com/shivemn/piegen/gateway/internal/stream"
	"github.com/shivemn/piegen/gateway/internal/tracing"
	"github.com/shivemn/piegen/gateway/internal/web"
	"github.com/shivemn/piegen/gateway/internal/webpush"
)

func main() {
	// Every log line goes through the redactor: these values, passwords in
	// connection URLs, and known secret patterns never reach the log.
	secrets := []string{os.Getenv("PIEGEN_WEBHOOK_SECRET"), os.Getenv("PIEGEN_RECEIPT_KEY"), os.Getenv("PIEGEN_VAPID_PRIVATE_KEY"),
		os.Getenv("PIEGEN_DEMO_SECRET"), os.Getenv("PIEGEN_RAZORPAY_KEY_SECRET"), os.Getenv("PIEGEN_RAZORPAY_WEBHOOK_SECRET")}
	secrets = append(secrets, logging.SecretsFromURL(os.Getenv("PIEGEN_DATABASE_URL"))...)
	secrets = append(secrets, logging.SecretsFromURL(os.Getenv("PIEGEN_REDIS_URL"))...)
	log := logging.New(os.Stdout, secrets...)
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
	if addr == "" && os.Getenv("PORT") != "" {
		addr = ":" + os.Getenv("PORT") // hosting platforms such as Render say where to listen
	}
	if addr == "" {
		addr = ":8080"
	}
	demoOn := os.Getenv("PIEGEN_DEMO") == "on"
	if demoOn {
		if err := checkDemoConfig(log); err != nil {
			return err
		}
	}
	var ready func(context.Context) error
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	// Traces go to an OTLP/HTTP receiver when OTEL_EXPORTER_OTLP_ENDPOINT is set.
	tracer := tracing.FromEnv("piegen-gateway", tracing.WithLogger(log))
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tracer.Shutdown(sctx)
	}()
	if tracer.Exporting() {
		log.Info("tracing on")
	}
	reg := &metrics.Registry{}
	apiMetrics := api.NewMetrics(reg)

	var apiHandler http.Handler
	var demoSvc *demo.Service
	if url := os.Getenv("PIEGEN_DATABASE_URL"); url != "" {
		conn, err := openDB(ctx, url)
		if err != nil {
			return err
		}
		defer conn.Close()

		rdb, err := openRedis(ctx, os.Getenv("PIEGEN_REDIS_URL"))
		if err != nil {
			return err
		}
		defer rdb.Close()
		ready = func(ctx context.Context) error {
			if err := conn.PingContext(ctx); err != nil {
				return err
			}
			return rdb.Ping(ctx).Err()
		}

		if demoOn {
			// The public demo starts each day empty.
			if _, err := demo.ResetIfNewDay(ctx, conn, rdb, time.Now(), log); err != nil {
				return err
			}
			go demo.Nightly(ctx, cancel, time.Now)
		}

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

		engine, err := policy.New(ctx)
		if err != nil {
			return err
		}
		log.Info("policy loaded", "version", engine.Version())

		rateLimit, err := strconv.Atoi(envOr("PIEGEN_RATE_LIMIT", "5"))
		if err != nil || rateLimit < 1 {
			return fmt.Errorf("PIEGEN_RATE_LIMIT: want a whole number of at least 1, got %q", os.Getenv("PIEGEN_RATE_LIMIT"))
		}
		budgets := budget.New(rdb, budget.Config{RateLimit: rateLimit})
		stepUpAbove, err := domain.ParseINR(envOr("PIEGEN_STEP_UP_ABOVE", "5000"))
		if err != nil || stepUpAbove < 0 {
			return fmt.Errorf("PIEGEN_STEP_UP_ABOVE: want rupees, got %q", os.Getenv("PIEGEN_STEP_UP_ABOVE"))
		}
		perHour, err := strconv.Atoi(envOr("PIEGEN_APPROVALS_PER_HOUR", "5"))
		if err != nil || perHour < 1 {
			return fmt.Errorf("PIEGEN_APPROVALS_PER_HOUR: want a whole number of at least 1, got %q", os.Getenv("PIEGEN_APPROVALS_PER_HOUR"))
		}
		guard := fatigue.Guard{Client: rdb, Limit: perHour}
		approvalTTL, err := time.ParseDuration(envOr("PIEGEN_APPROVAL_TTL", "10m"))
		if err != nil || approvalTTL < time.Minute || approvalTTL >= budgets.HoldTTL() {
			return fmt.Errorf("PIEGEN_APPROVAL_TTL: want at least 1m and under the budget hold (%s), got %q",
				budgets.HoldTTL(), os.Getenv("PIEGEN_APPROVAL_TTL"))
		}
		recentWindow, err := time.ParseDuration(envOr("PIEGEN_RECENT_WINDOW", "10m"))
		if err != nil || recentWindow < time.Minute {
			return fmt.Errorf("PIEGEN_RECENT_WINDOW: want a duration of at least 1m, got %q", os.Getenv("PIEGEN_RECENT_WINDOW"))
		}
		undoWindow, err := time.ParseDuration(envOr("PIEGEN_UNDO_WINDOW", "168h"))
		if err != nil || undoWindow < time.Minute {
			return fmt.Errorf("PIEGEN_UNDO_WINDOW: want a duration of at least 1m, got %q", os.Getenv("PIEGEN_UNDO_WINDOW"))
		}
		features := risk.RedisFeatures{Client: rdb}
		scorer, desc, err := risk.FromConfig(risk.Config{
			Scorer: os.Getenv("PIEGEN_RISK_SCORER"), Payee: os.Getenv("PIEGEN_PAYEE_RISK"),
		}, features)
		if err != nil {
			return err
		}
		log.Info("risk scoring", "scorer", desc)
		decider := &pipeline.Pipeline{
			Agents: store.Agents{DB: conn}, Mandates: store.Mandates{DB: conn}, Policy: engine,
			Budget: budgets, Risk: scorer, Recorder: store.Decisions{DB: conn, ApprovalTTL: approvalTTL, StepUpAbove: stepUpAbove, UndoWindow: undoWindow},
			Fatigue: guard, Log: log,
			History: store.Intents{DB: conn}, RecentWindow: recentWindow,
		}
		hub := &stream.Hub{DB: conn, Owners: store.Agents{DB: conn}, Log: log}
		go func() {
			if err := hub.Run(ctx); err != nil && ctx.Err() == nil {
				log.Error("event stream stopped", "err", err)
			}
		}()
		deps := api.Deps{
			Verifier: &auth.Verifier{Keys: store.Keys{DB: conn}, Nonces: auth.RedisNonces{Client: rdb}},
			Mandates: &mandates.Service{Store: store.Mandates{DB: conn}},
			Intents:  &intents.Service{Store: store.Intents{DB: conn}},
			Decider:  decider,
			Ledger:   store.Ledger{DB: conn},
			Log:      log,

			AgentMandates: store.Mandates{DB: conn},
			Budgets:       budgets,
			Users:         store.Users{DB: conn},
			Stream:        hub,
			Lists:         store.Lists{DB: conn},
			DashboardOrigins: splitList(envOr("PIEGEN_DASHBOARD_ORIGINS",
				"http://localhost:5173,http://localhost:4173,http://127.0.0.1:5173,http://127.0.0.1:4173")),
		}
		if deps.Receipts, err = receiptSigner(log); err != nil {
			return err
		}
		deps.PINs = &stepup.Service{Store: store.Users{DB: conn}}
		deps.Approvals = &approvals.Service{Store: store.Approvals{DB: conn}, Budget: budgets, PINs: deps.PINs, Log: log}
		deps.Agents = agentAdmin{Agents: store.Agents{DB: conn}, guard: guard}
		vapid, err := vapidKey(log)
		if err != nil {
			return err
		}
		deps.PushKey = vapid.PublicKey()
		deps.Push = &push.Service{
			Store: store.Push{DB: conn}, Approvals: deps.Approvals, Owners: store.Agents{DB: conn}, Log: log,
			Sender:    &webpush.Sender{VAPID: vapid, Subject: envOr("PIEGEN_VAPID_SUBJECT", "https://github.com/shivemn/piegen")},
			PublicURL: envOr("PIEGEN_PUBLIC_URL", envOr("RENDER_EXTERNAL_URL", "http://localhost:8080")),
		}
		rec := &reconcile.Reconciler{Store: store.Reconcile{DB: conn}, Decider: decider, Budget: budgets, Notifier: deps.Push,
			HoldTTL: budgets.HoldTTL(), Log: log}
		sim, rzp, err := rails(log)
		if err != nil {
			return err
		}
		var client rail.Full
		switch {
		case sim != nil && rzp != nil:
			client = &rail.Router{Default: sim, Others: []rail.Full{rzp}}
		case sim != nil:
			client = sim
		case rzp != nil:
			client = rzp
		}
		if client != nil {
			decider.Merchants = &merchants.Directory{Source: client}
			payer := envOr("PIEGEN_PAYER_VPA", "user@piegen")
			svc := &payments.Service{
				Rail: client, Store: store.Payments{DB: conn}, Budget: budgets,
				PayerVPA: payer, History: features, Log: log,
			}
			reversals := store.Reversals{DB: conn}
			deps.Reversals = &reversal.Service{Store: reversals, Rail: client, RailName: client.Name(), Budget: budgets,
				Alerts: deps.Push, Agents: reversals, Holds: budgets, Log: log}
			deps.Payments = svc
			deps.Approvals.Payments = svc
			rec.Payments = svc
			rec.Reversals = deps.Reversals
			if sim != nil {
				deps.RailWebhook = &railsim.Webhook{Secret: []byte(os.Getenv("PIEGEN_WEBHOOK_SECRET")), Apply: svc.Apply,
					ApplyRefund: deps.Reversals.ApplyRefund, Log: log}
			}
			if secret := os.Getenv("PIEGEN_RAZORPAY_WEBHOOK_SECRET"); rzp != nil && secret != "" {
				deps.RazorpayWebhook = &razorpay.Webhook{Secret: []byte(secret), Client: rzp, Apply: svc.Apply,
					ApplyRefund: deps.Reversals.ApplyRefund, Log: log}
			}
			if every := envOr("PIEGEN_DRILL_EVERY", "168h"); every != "off" && sim != nil {
				d, err := time.ParseDuration(every)
				if err != nil || d < time.Minute {
					return fmt.Errorf("PIEGEN_DRILL_EVERY: want a duration of at least 1m or \"off\", got %q", every)
				}
				drill := &reversal.Drill{Rail: sim, Store: reversals, PayerVPA: payer, Every: d, Log: log} // the simulator's drill payee
				go drill.Run(ctx, min(d, time.Hour))
				log.Info("refund drill scheduled", "every", d)
			}
		} else {
			log.Warn("no rail is set (PIEGEN_RAIL_URL or PIEGEN_RAZORPAY_KEY_ID): authorised payments are not sent")
		}
		deps.Metrics = apiMetrics
		if demoOn {
			if demoSvc, err = demoService(conn, rdb, log); err != nil {
				return err
			}
			deps.Demo = demoSvc
		}
		store.RegisterGauges(reg, conn)
		apiHandler = api.Handler(deps)
		if demoSvc != nil {
			demoSvc.API = apiHandler
		}

		if every := envOr("PIEGEN_RECONCILE_EVERY", "1m"); every != "off" {
			d, err := time.ParseDuration(every)
			if err != nil || d < time.Second {
				return fmt.Errorf("PIEGEN_RECONCILE_EVERY: want a duration of at least 1s or \"off\", got %q", every)
			}
			go rec.Run(ctx, d)
			log.Info("reconciler started", "every", d)
		}
	} else {
		log.Warn("PIEGEN_DATABASE_URL is not set: serving /healthz only")
	}

	if maddr := os.Getenv("PIEGEN_METRICS_ADDR"); maddr != "" {
		// A separate port, so /metrics is never public by accident.
		mux := http.NewServeMux()
		mux.Handle("GET /metrics", reg.Handler())
		go func() {
			if err := server.Run(ctx, maddr, mux, 5*time.Second, log); err != nil {
				log.Error("metrics server stopped", "err", err)
			}
		}()
	}
	h := apiMetrics.Middleware(server.Routes(apiHandler, web.Handler()))
	if demoSvc != nil {
		h = demoSvc.Middleware(h)
	}
	h = tracer.Middleware(server.WithReadiness(h, ready))
	err := server.Run(ctx, addr, h, 10*time.Second, log)
	if cause := context.Cause(ctx); errors.Is(cause, demo.ErrNightlyReset) {
		return cause // exit, so the platform restarts the gateway into a fresh day
	}
	return err
}

// agentAdmin reinstates agents and clears their approval count.
type agentAdmin struct {
	store.Agents
	guard fatigue.Guard
}

func (a agentAdmin) ResetFatigue(ctx context.Context, agentID string) error {
	return a.guard.Reset(ctx, agentID)
}

// vapidKey loads PIEGEN_VAPID_PRIVATE_KEY, or makes a throwaway key for local runs.
func vapidKey(log *slog.Logger) (*webpush.VAPID, error) {
	if v := os.Getenv("PIEGEN_VAPID_PRIVATE_KEY"); v != "" {
		scalar, err := webpush.B64.DecodeString(v)
		if err != nil {
			return nil, fmt.Errorf("PIEGEN_VAPID_PRIVATE_KEY: %w", err)
		}
		return webpush.NewVAPID(scalar)
	}
	log.Warn("PIEGEN_VAPID_PRIVATE_KEY is not set: web push uses a throwaway key until restart")
	v, _, err := webpush.GenerateVAPID()
	return v, err
}

// receiptSigner loads PIEGEN_RECEIPT_KEY, or makes a throwaway key for local runs.
func receiptSigner(log *slog.Logger) (*receipt.Signer, error) {
	seed := make([]byte, 32)
	if v := os.Getenv("PIEGEN_RECEIPT_KEY"); v != "" {
		b, err := base64.StdEncoding.DecodeString(v)
		if err != nil {
			return nil, fmt.Errorf("PIEGEN_RECEIPT_KEY: %w", err)
		}
		seed = b
	} else {
		if _, err := rand.Read(seed); err != nil {
			return nil, err
		}
		log.Warn("PIEGEN_RECEIPT_KEY is not set: receipts are signed with a throwaway key until restart")
	}
	s, err := receipt.NewSigner(seed)
	if err != nil {
		return nil, fmt.Errorf("PIEGEN_RECEIPT_KEY: %w", err)
	}
	log.Info("receipt key", "key_id", s.KeyID())
	return s, nil
}

// rails builds the simulator's client (PIEGEN_RAIL_URL) and Razorpay's
// (PIEGEN_RAZORPAY_KEY_ID), each nil when it isn't configured.
func rails(log *slog.Logger) (*railsim.Client, *razorpay.Client, error) {
	var sim *railsim.Client
	if u := os.Getenv("PIEGEN_RAIL_URL"); u != "" {
		if len(os.Getenv("PIEGEN_WEBHOOK_SECRET")) < 16 {
			return nil, nil, fmt.Errorf("PIEGEN_WEBHOOK_SECRET must be at least 16 characters when PIEGEN_RAIL_URL is set")
		}
		sim = &railsim.Client{BaseURL: u}
	}
	id := os.Getenv("PIEGEN_RAZORPAY_KEY_ID")
	if id == "" {
		return sim, nil, nil
	}
	if !strings.HasPrefix(id, "rzp_test_") {
		return nil, nil, fmt.Errorf("PIEGEN_RAZORPAY_KEY_ID must be a test-mode key (rzp_test_...): this rail never moves real money")
	}
	secret := os.Getenv("PIEGEN_RAZORPAY_KEY_SECRET")
	if secret == "" {
		return nil, nil, fmt.Errorf("PIEGEN_RAZORPAY_KEY_SECRET is required with PIEGEN_RAZORPAY_KEY_ID")
	}
	ms, err := parseMerchants(envOr("PIEGEN_RAZORPAY_MERCHANTS", "grocer@okaxis|Kirana Mart|groceries"))
	if err != nil {
		return nil, nil, err
	}
	rzp := &razorpay.Client{KeyID: id, KeySecret: secret, BaseURL: os.Getenv("PIEGEN_RAZORPAY_URL"), Merchants: ms,
		Referer: envOr("PIEGEN_PUBLIC_URL", envOr("RENDER_EXTERNAL_URL", "")), Log: log}
	switch flow := envOr("PIEGEN_RAZORPAY_FLOW", "checkout"); flow {
	case "checkout":
		rzp.Checkout = &checkout.Payer{Log: log}
	case "s2s":
	default:
		return nil, nil, fmt.Errorf("PIEGEN_RAZORPAY_FLOW: want checkout or s2s, got %q", flow)
	}
	vpas := make([]string, len(ms))
	for i, m := range ms {
		vpas[i] = m.VPA
	}
	log.Info("razorpay test mode on", "merchants", strings.Join(vpas, ","), "flow", envOr("PIEGEN_RAZORPAY_FLOW", "checkout"),
		"webhooks", os.Getenv("PIEGEN_RAZORPAY_WEBHOOK_SECRET") != "")
	return sim, rzp, nil
}

// parseMerchants reads vpa|name|category;vpa|name|category.
func parseMerchants(s string) ([]rail.Payee, error) {
	var out []rail.Payee
	for _, item := range strings.Split(s, ";") {
		if item = strings.TrimSpace(item); item == "" {
			continue
		}
		f := strings.Split(item, "|")
		if len(f) != 3 || !strings.Contains(f[0], "@") || f[2] == "" {
			return nil, fmt.Errorf("PIEGEN_RAZORPAY_MERCHANTS: want vpa|name|category, got %q", item)
		}
		out = append(out, rail.Payee{VPA: strings.TrimSpace(f[0]), Name: strings.TrimSpace(f[1]), Category: strings.TrimSpace(f[2])})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("PIEGEN_RAZORPAY_MERCHANTS lists no merchants")
	}
	return out, nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// openRedis connects and waits up to 30 s for Redis, like openDB.
func openRedis(ctx context.Context, url string) (*redis.Client, error) {
	if url == "" {
		return nil, fmt.Errorf("PIEGEN_REDIS_URL is required when PIEGEN_DATABASE_URL is set")
	}
	opt, err := redis.ParseURL(url)
	if err != nil {
		return nil, fmt.Errorf("PIEGEN_REDIS_URL: %w", err)
	}
	rdb := redis.NewClient(opt)
	deadline := time.Now().Add(30 * time.Second)
	for {
		pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		err = rdb.Ping(pingCtx).Err()
		cancel()
		if err == nil {
			return rdb, nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			rdb.Close()
			return nil, fmt.Errorf("redis unreachable: %w", err)
		}
		time.Sleep(time.Second)
	}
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

// splitList splits a comma-separated setting, dropping blanks.
func splitList(v string) []string {
	var out []string
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// demoService configures the public demo from the environment.
func demoService(conn *sql.DB, rdb redis.UniversalClient, log *slog.Logger) (*demo.Service, error) {
	secret := os.Getenv("PIEGEN_DEMO_SECRET")
	if len(secret) < 32 {
		return nil, fmt.Errorf("PIEGEN_DEMO=on needs PIEGEN_DEMO_SECRET of at least 32 characters")
	}
	shops := strings.TrimRight(os.Getenv("PIEGEN_DEMO_SHOPS_URL"), "/")
	if shops == "" {
		return nil, fmt.Errorf("PIEGEN_DEMO=on needs PIEGEN_DEMO_SHOPS_URL, the simulator's public URL")
	}
	log.Info("public demo on", "shops", shops, "ip_header", os.Getenv("PIEGEN_CLIENT_IP_HEADER"))
	return &demo.Service{DB: conn, Redis: rdb, Secret: []byte(secret), ShopsURL: shops,
		IPHeader: os.Getenv("PIEGEN_CLIENT_IP_HEADER"), Log: log}, nil
}

// Check destructive demo settings before opening either data store.
func checkDemoConfig(log *slog.Logger) error {
	if os.Getenv("PIEGEN_DEMO_RESET") != "dedicated-stores" {
		return errors.New("demo reset disabled: set PIEGEN_DEMO_RESET=dedicated-stores only for disposable Postgres and Redis databases")
	}
	for _, key := range []string{"PIEGEN_DATABASE_URL", "PIEGEN_REDIS_URL", "PIEGEN_RAIL_URL", "PIEGEN_RECEIPT_KEY"} {
		if strings.TrimSpace(os.Getenv(key)) == "" {
			return fmt.Errorf("demo requires %s", key)
		}
	}
	if os.Getenv("PIEGEN_MIGRATE") == "false" || os.Getenv("PIEGEN_RAZORPAY_KEY_ID") != "" {
		return errors.New("demo requires migrations and the simulator alone")
	}
	if _, err := demoService(nil, nil, log); err != nil {
		return err
	}
	if _, _, err := rails(log); err != nil {
		return err
	}
	if _, err := receiptSigner(log); err != nil {
		return err
	}
	if os.Getenv("PIEGEN_VAPID_PRIVATE_KEY") != "" {
		if _, err := vapidKey(log); err != nil {
			return err
		}
	}
	return nil
}
