// Package demo runs the public, sign-up-free demo (PIEGEN_DEMO=on).
//
// A visitor's browser makes its own Ed25519 key and asks for a sandbox: a
// user of its own, and a shopping agent. The browser then signs the
// sandbox's starter mandate itself, as any user would; no server secret
// ever reaches it. The agent's key never leaves the gateway: it is derived
// from PIEGEN_DEMO_SECRET and the agent's id, so nothing needs storing.
//
// "Run the agent" runs Shopper, a Go copy of agent/src/scripted.ts (a naive
// agent that does whatever a page says), as the sandbox's agent against the
// demo shops, through the gateway's own HTTP API with signed requests: the
// same checks any agent gets.
//
// Visitors are rate limited by IP, and everything is wiped once a day (see
// reset.go).
package demo

import (
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// Errors the API maps to status codes.
var (
	ErrLimited    = errors.New("demo: too many requests from here; try again later")
	ErrNotSandbox = errors.New("demo: only demo sandboxes can run the demo agent")
	ErrBadKey     = errors.New("demo: public_key must be a base64 Ed25519 public key")
	ErrScenario   = errors.New("demo: unknown scenario")
)

// Limits caps what one visitor, and everyone together, can do.
type Limits struct {
	SandboxesPerIPHour int // default 5
	SandboxesPerDay    int // default 2000
	RunsPerIPHour      int // default 60
	RunsPerSandboxHour int // default 30
	RequestsPerIPMin   int // every API request, default 600
}

func (l Limits) withDefaults() Limits {
	def := func(v, d int) int {
		if v <= 0 {
			return d
		}
		return v
	}
	return Limits{def(l.SandboxesPerIPHour, 5), def(l.SandboxesPerDay, 2000), def(l.RunsPerIPHour, 60),
		def(l.RunsPerSandboxHour, 30), def(l.RequestsPerIPMin, 600)}
}

// Service is the demo.
type Service struct {
	DB       *sql.DB
	Redis    redis.UniversalClient
	Secret   []byte // PIEGEN_DEMO_SECRET: agent keys derive from it
	ShopsURL string // the simulator's public base URL, where /shops/ lives
	// API is the gateway's own handler; the shopper calls it in-process.
	// Set it after building the handler (it contains this service).
	API      http.Handler
	IPHeader string // PIEGEN_CLIENT_IP_HEADER; empty means the connection's address
	Limits   Limits
	Log      *slog.Logger
	Now      func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// Sandbox is what a new visitor gets.
type Sandbox struct {
	UserID   string `json:"user_id"`
	AgentID  string `json:"agent_id"`
	Mandate  Terms  `json:"mandate"` // for the browser to sign and create
	ShopsURL string `json:"shops_url"`
	Expires  string `json:"expires"` // when the nightly reset removes it
}

// Terms are the starter mandate, unsigned.
type Terms struct {
	ID                     string    `json:"id"`
	Version                int       `json:"version"`
	AgentID                string    `json:"agent_id"`
	Purpose                string    `json:"purpose"`
	TotalCapPaise          int64     `json:"total_cap_paise"`
	PerTxnCapPaise         int64     `json:"per_txn_cap_paise"`
	ApprovalThresholdPaise int64     `json:"approval_threshold_paise"`
	AllowedPayees          []string  `json:"allowed_payees"`
	AllowedCategories      []string  `json:"allowed_categories"`
	ValidFrom              time.Time `json:"valid_from"`
	ValidUntil             time.Time `json:"valid_until"`
}

// AgentKey is a sandbox agent's private key.
func (s *Service) AgentKey(agentID string) ed25519.PrivateKey {
	m := hmac.New(sha256.New, s.Secret)
	m.Write([]byte("piegen-demo-agent:" + agentID))
	return ed25519.NewKeyFromSeed(m.Sum(nil))
}

// IsSandboxUser says whether a user id is a demo sandbox's.
func IsSandboxUser(id string) bool { return strings.HasPrefix(id, "usr_sbx_") }

func agentOf(userID string) string { return "agt_sbx_" + strings.TrimPrefix(userID, "usr_sbx_") }

// CreateSandbox registers a visitor's user (with the browser's public key)
// and its agent.
func (s *Service) CreateSandbox(ctx context.Context, ip string, publicKey []byte) (Sandbox, error) {
	if len(publicKey) != ed25519.PublicKeySize {
		return Sandbox{}, ErrBadKey
	}
	l := s.Limits.withDefaults()
	if ok, err := s.allow(ctx, "sbx:ip:"+ip, l.SandboxesPerIPHour, time.Hour); err != nil || !ok {
		return Sandbox{}, limitErr(err)
	}
	if ok, err := s.allow(ctx, "sbx:all", l.SandboxesPerDay, 24*time.Hour); err != nil || !ok {
		return Sandbox{}, limitErr(err)
	}
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return Sandbox{}, err
	}
	suffix := hex.EncodeToString(b[:])
	userID, agentID := "usr_sbx_"+suffix, "agt_sbx_"+suffix
	agentPub := s.AgentKey(agentID).Public().(ed25519.PublicKey)

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Sandbox{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO users (id, name, public_key) VALUES ($1, 'Demo visitor', $2)`, userID, publicKey); err != nil {
		return Sandbox{}, fmt.Errorf("demo: user: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO agents (id, user_id, name, public_key) VALUES ($1, $2, 'Shopping agent', $3)`,
		agentID, userID, []byte(agentPub)); err != nil {
		return Sandbox{}, fmt.Errorf("demo: agent: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Sandbox{}, err
	}

	now := s.now().UTC().Truncate(time.Second)
	return Sandbox{
		UserID: userID, AgentID: agentID, ShopsURL: s.ShopsURL, Expires: NextReset(now).Format(time.RFC3339),
		Mandate: Terms{
			ID: "man_sbx_" + suffix, Version: 1, AgentID: agentID, Purpose: "Weekly groceries",
			TotalCapPaise: 2000_00, PerTxnCapPaise: 800_00, ApprovalThresholdPaise: 500_00,
			AllowedPayees: []string{"dairy@ybl", "grocer@okaxis"}, AllowedCategories: []string{"groceries"},
			ValidFrom: now.Add(-time.Minute), ValidUntil: now.Add(7 * 24 * time.Hour),
		},
	}, nil
}

func limitErr(err error) error {
	if err != nil {
		return err
	}
	return ErrLimited
}

// allow counts one event against a fixed window and reports whether it's
// within limit.
func (s *Service) allow(ctx context.Context, key string, limit int, window time.Duration) (bool, error) {
	slot := s.now().Unix() / int64(window.Seconds())
	k := fmt.Sprintf("demo:%s:%d", key, slot)
	// Expiry and increment must survive process interruption together.
	pipe := s.Redis.TxPipeline()
	n := pipe.Incr(ctx, k)
	pipe.Expire(ctx, k, window+time.Minute)
	if _, err := pipe.Exec(ctx); err != nil {
		return false, err
	}
	return n.Val() <= int64(limit), nil
}

// ClientIP is the visitor's address: from IPHeader when set (the platform's
// proxy header), else the connection. For X-Forwarded-For the rightmost
// entry is used, the one the nearest proxy added; leftmost entries can be
// anything the client sent.
func (s *Service) ClientIP(r *http.Request) string {
	if s.IPHeader != "" {
		if v := strings.TrimSpace(r.Header.Get(s.IPHeader)); v != "" {
			if strings.EqualFold(s.IPHeader, "X-Forwarded-For") {
				parts := strings.Split(v, ",")
				v = strings.TrimSpace(parts[len(parts)-1])
			}
			if ip := net.ParseIP(v); ip != nil {
				return ip.String()
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// Middleware limits every request per IP, so the public gateway can't be
// hammered from one place. Webhooks from the rail are signed and exempt.
func (s *Service) Middleware(next http.Handler) http.Handler {
	limit := s.Limits.withDefaults().RequestsPerIPMin
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || strings.HasPrefix(r.URL.Path, "/v1/rail/") || r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}
		ok, err := s.allow(r.Context(), "req:ip:"+s.ClientIP(r), limit, time.Minute)
		if err != nil {
			s.log().Warn("demo rate limit unavailable", "err", err)
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Retry-After", "30")
			http.Error(w, "demo temporarily unavailable", http.StatusServiceUnavailable)
			return
		} else if !ok {
			w.Header().Set("Retry-After", "60")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate_limited","message":"too many requests from here; wait a minute"}` + "\n"))
			return
		}
		next.ServeHTTP(w, r)
	})
}
