// Command piegen-demo sets up the Claude Desktop demo against a running
// local stack (docker compose -f deploy/docker-compose.yml up -d --build):
//
//	go run ./gateway/cmd/piegen-demo                 make keys, register the user and agent, sign a mandate,
//	                                                 print the Claude Desktop config
//	go run ./gateway/cmd/piegen-demo -write-config   ...and add Piegen to Claude Desktop's config file
//	go run ./gateway/cmd/piegen-demo -status         the demo agent's payments, newest first
//
// Keys are kept in .piegen-demo/ (git-ignored), so running it again reuses
// them. The user and agent rows go straight into Postgres, because there is
// no sign-up flow yet; the mandate goes through the API, signed with the
// user's key, as the dashboard will do it.
package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/shivemn/piegen/gateway/internal/api"
	"github.com/shivemn/piegen/gateway/internal/auth"
	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/mandates"
)

type config struct {
	dbURL, gatewayURL, dir, userID, agentID, mandateID, mcpEntry, desktopConfig string
	writeConfig, status                                                         bool
}

func main() {
	var c config
	flag.StringVar(&c.dbURL, "db", envOr("PIEGEN_DATABASE_URL", "postgres://piegen:piegen@localhost:5432/piegen?sslmode=disable"), "Postgres URL")
	flag.StringVar(&c.gatewayURL, "gateway", envOr("PIEGEN_GATEWAY_URL", "http://localhost:8080"), "gateway URL")
	flag.StringVar(&c.dir, "dir", ".piegen-demo", "where the demo keys are kept")
	flag.StringVar(&c.userID, "user", "usr_demo", "the demo user's id")
	flag.StringVar(&c.agentID, "agent", "agt_desktop", "the demo agent's id")
	flag.StringVar(&c.mandateID, "mandate", "man_groceries", "the demo mandate's id")
	flag.StringVar(&c.mcpEntry, "mcp", filepath.Join("mcp-server", "dist", "src", "index.js"), "the built MCP server")
	flag.BoolVar(&c.writeConfig, "write-config", false, "add Piegen to Claude Desktop's config file (a backup is kept)")
	flag.StringVar(&c.desktopConfig, "config", "", "Claude Desktop's config file (default: found automatically)")
	flag.BoolVar(&c.status, "status", false, "show the demo agent's payments and stop")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var err error
	if c.status {
		err = status(ctx, c)
	} else {
		err = setup(ctx, c)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "piegen-demo:", err)
		os.Exit(1)
	}
}

func setup(ctx context.Context, c config) error {
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		return err
	}
	userKey, err := loadOrMakeKey(filepath.Join(c.dir, "user.key"))
	if err != nil {
		return err
	}
	agentKeyFile := filepath.Join(c.dir, "agent.key")
	agentKey, err := loadOrMakeKey(agentKeyFile)
	if err != nil {
		return err
	}

	db, err := sql.Open("pgx", c.dbURL)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("Postgres at %s: %w (is the stack up? docker compose -f deploy/docker-compose.yml up -d --build)", c.dbURL, err)
	}
	if err := register(ctx, db, c, userKey, agentKey); err != nil {
		return err
	}
	fmt.Printf("user %s and agent %s registered\n", c.userID, c.agentID)

	gw := &client{base: strings.TrimRight(c.gatewayURL, "/"), id: c.userID, key: userKey}
	m, err := ensureMandate(ctx, gw, c)
	if err != nil {
		return err
	}
	fmt.Printf("mandate %s: %s, %s in total, %s a payment, approval above %s, payees %s, until %s\n",
		m.ID, m.Purpose, domain.Money(m.TotalCapPaise), domain.Money(m.PerTxnCapPaise), domain.Money(m.ApprovalThresholdPaise),
		strings.Join(m.AllowedPayees, ", "), m.ValidUntil.Local().Format("2 Jan 15:04"))

	entry, err := filepath.Abs(c.mcpEntry)
	if err != nil {
		return err
	}
	if _, err := os.Stat(entry); err != nil {
		fmt.Printf("\nnote: %s is not built yet; run: cd mcp-server && npm ci && npm run build\n", entry)
	}
	keyPath, _ := filepath.Abs(agentKeyFile)
	node, err := exec.LookPath("node")
	if err != nil {
		node = "node" // Claude Desktop will look for it on PATH
	}
	server := map[string]any{
		"command": node,
		"args":    []string{entry},
		"env": map[string]string{
			"PIEGEN_GATEWAY_URL":    c.gatewayURL,
			"PIEGEN_AGENT_ID":       c.agentID,
			"PIEGEN_AGENT_KEY_FILE": keyPath,
		},
	}
	snippet, _ := json.MarshalIndent(map[string]any{"mcpServers": map[string]any{"piegen": server}}, "", "  ")
	fmt.Printf("\nClaude Desktop config entry (Settings > Desktop app > Extensions > Edit config):\n%s\n", snippet)

	if c.writeConfig {
		path, err := writeDesktopConfig(c.desktopConfig, server)
		if err != nil {
			return err
		}
		fmt.Printf("\nadded \"piegen\" to %s (the old file is in %s.bak)\nQuit Claude Desktop fully and start it again to load it.\n", path, path)
	}
	return nil
}

// loadOrMakeKey reads a base64 Ed25519 seed, or makes one and saves it.
func loadOrMakeKey(path string) (ed25519.PrivateKey, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		seed := make([]byte, ed25519.SeedSize)
		if _, err := rand.Read(seed); err != nil {
			return nil, err
		}
		if err := os.WriteFile(path, []byte(base64.StdEncoding.EncodeToString(seed)+"\n"), 0o600); err != nil {
			return nil, err
		}
		return ed25519.NewKeyFromSeed(seed), nil
	}
	if err != nil {
		return nil, err
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("%s is not a base64 Ed25519 seed; delete it to make a new one", path)
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// register adds the user and agent, or updates their keys to the ones in
// the demo folder. A revoked agent stays revoked: pick another -agent.
func register(ctx context.Context, db *sql.DB, c config, userKey, agentKey ed25519.PrivateKey) error {
	upub, apub := []byte(userKey.Public().(ed25519.PublicKey)), []byte(agentKey.Public().(ed25519.PublicKey))
	if _, err := db.ExecContext(ctx, `INSERT INTO users (id, name, public_key) VALUES ($1, 'Demo user', $2)
		ON CONFLICT (id) DO UPDATE SET public_key = EXCLUDED.public_key`, c.userID, upub); err != nil {
		return fmt.Errorf("register user: %w (has the gateway started and run its migrations?)", err)
	}
	var owner, status string
	err := db.QueryRowContext(ctx, `SELECT user_id, status FROM agents WHERE id = $1`, c.agentID).Scan(&owner, &status)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		_, err = db.ExecContext(ctx, `INSERT INTO agents (id, user_id, name, public_key) VALUES ($1, $2, 'Claude Desktop', $3)`,
			c.agentID, c.userID, apub)
		return err
	case err != nil:
		return err
	case owner != c.userID:
		return fmt.Errorf("agent %s belongs to %s, not %s", c.agentID, owner, c.userID)
	case status == string(domain.AgentRevoked):
		return fmt.Errorf("agent %s was revoked by the kill switch and stays revoked; run again with -agent agt_desktop2", c.agentID)
	}
	_, err = db.ExecContext(ctx, `UPDATE agents SET public_key = $2 WHERE id = $1`, c.agentID, apub)
	return err
}

// ensureMandate reuses the mandate if it is still usable, and otherwise
// signs a new one (a new version if the id is taken).
func ensureMandate(ctx context.Context, gw *client, c config) (api.MandateJSON, error) {
	var cur api.MandateJSON
	code, err := gw.do(ctx, http.MethodGet, "/v1/mandates/"+c.mandateID, nil, &cur)
	if err != nil {
		return cur, err
	}
	now := time.Now()
	if code == http.StatusOK && cur.AgentID == c.agentID && cur.Status == string(domain.MandateActive) &&
		now.Before(cur.ValidUntil.Add(-24*time.Hour)) {
		return cur, nil
	}
	m := domain.Mandate{
		ID: c.mandateID, Version: 1, AgentID: c.agentID, Purpose: "weekly groceries",
		TotalCap: domain.Rupees(2000), PerTxnCap: domain.Rupees(800), ApprovalThreshold: domain.Rupees(500),
		AllowedPayees:     []string{"grocer@okaxis", "dairy@ybl"},
		AllowedCategories: []string{"groceries"},
		ValidFrom:         now.Add(-time.Minute).Truncate(time.Second).UTC(),
		ValidUntil:        now.Add(7 * 24 * time.Hour).Truncate(time.Second).UTC(),
	}
	path := "/v1/mandates"
	if code == http.StatusOK {
		m.Version = cur.Version + 1
		path = "/v1/mandates/" + c.mandateID + "/versions"
	}
	sig := ed25519.Sign(gw.key, mandates.SigningBytes(c.userID, m))
	body := api.MandateJSON{
		ID: m.ID, Version: m.Version, AgentID: m.AgentID, Purpose: m.Purpose,
		TotalCapPaise: int64(m.TotalCap), PerTxnCapPaise: int64(m.PerTxnCap), ApprovalThresholdPaise: int64(m.ApprovalThreshold),
		AllowedPayees: m.AllowedPayees, AllowedCategories: m.AllowedCategories, ValidFrom: m.ValidFrom, ValidUntil: m.ValidUntil,
		Signature: base64.StdEncoding.EncodeToString(sig),
	}
	var out api.MandateJSON
	code, err = gw.do(ctx, http.MethodPost, path, body, &out)
	if err != nil {
		return out, err
	}
	if code != http.StatusCreated && code != http.StatusOK {
		return out, fmt.Errorf("the gateway refused the mandate: HTTP %d", code)
	}
	return out, nil
}

// desktopConfigPath finds the config file Claude Desktop reads. Some
// Windows installs keep it under %LOCALAPPDATA%\Claude-Data\<id>\ rather
// than %APPDATA%\Claude\; if exactly one of those exists, it wins.
func desktopConfigPath() (string, error) {
	if runtime.GOOS == "windows" {
		if local := os.Getenv("LOCALAPPDATA"); local != "" {
			found, _ := filepath.Glob(filepath.Join(local, "Claude-Data", "*", "claude_desktop_config.json"))
			if len(found) == 1 {
				return found[0], nil
			}
			if len(found) > 1 {
				return "", fmt.Errorf("several Claude Desktop configs found (%s); pick one with -config", strings.Join(found, ", "))
			}
		}
	}
	dir, err := os.UserConfigDir() // %APPDATA% on Windows, ~/Library/Application Support on macOS
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "Claude", "claude_desktop_config.json"), nil
}

// writeDesktopConfig sets mcpServers.piegen in Claude Desktop's config,
// keeping everything else in it (numbers exactly as they were).
func writeDesktopConfig(path string, server map[string]any) (string, error) {
	if path == "" {
		var err error
		if path, err = desktopConfigPath(); err != nil {
			return "", err
		}
	}
	cfg := map[string]any{}
	old, err := os.ReadFile(path)
	switch {
	case err == nil:
		if len(bytes.TrimSpace(old)) > 0 {
			dec := json.NewDecoder(bytes.NewReader(old))
			dec.UseNumber()
			if err := dec.Decode(&cfg); err != nil {
				return "", fmt.Errorf("%s is not valid JSON; fix it or add the snippet by hand: %w", path, err)
			}
		}
		if err := os.WriteFile(path+".bak", old, 0o600); err != nil {
			return "", err
		}
	case errors.Is(err, os.ErrNotExist):
		if runtime.GOOS == "linux" {
			return "", errors.New("Claude Desktop runs on Windows and macOS; add the snippet by hand")
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return "", err
		}
	default:
		return "", err
	}
	servers, _ := cfg["mcpServers"].(map[string]any)
	if servers == nil {
		servers = map[string]any{}
	}
	servers["piegen"] = server
	cfg["mcpServers"] = servers
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(cfg); err != nil {
		return "", err
	}
	return path, os.WriteFile(path, out.Bytes(), 0o600)
}

func status(ctx context.Context, c config) error {
	db, err := sql.Open("pgx", c.dbURL)
	if err != nil {
		return err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT p.id, p.payee_vpa, p.amount_paise, p.state, p.created_at,
			COALESCE(d.verdict, ''), COALESCE(array_to_string(d.reasons, ', '), '')
		FROM payment_intents p LEFT JOIN decisions d ON d.intent_id = p.id
		WHERE p.agent_id = $1 ORDER BY p.created_at DESC LIMIT 20`, c.agentID)
	if err != nil {
		return err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var id, payee, state, verdict, reasons string
		var paise int64
		var at time.Time
		if err := rows.Scan(&id, &payee, &paise, &state, &at, &verdict, &reasons); err != nil {
			return err
		}
		if reasons != "" {
			reasons = " (" + reasons + ")"
		}
		fmt.Printf("%s  %-28s %10s  %-16s %-14s %s%s\n", at.Local().Format("15:04:05"), id, domain.Money(paise), payee, state, verdict, reasons)
		n++
	}
	if n == 0 {
		fmt.Printf("no payments from %s yet\n", c.agentID)
	}
	return rows.Err()
}

// client sends signed requests as the demo user.
type client struct {
	base string
	id   string
	key  ed25519.PrivateKey
}

func (c *client) do(ctx context.Context, method, path string, in, out any) (int, error) {
	var body []byte
	if in != nil {
		body, _ = json.Marshal(in)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	nonce := make([]byte, 16)
	_, _ = rand.Read(nonce)
	if err := auth.SignRequest(req, c.id, c.key, time.Now(), base64.RawURLEncoding.EncodeToString(nonce)); err != nil {
		return 0, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("gateway at %s: %w (is the stack up?)", c.base, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 && resp.StatusCode != http.StatusNotFound {
		return resp.StatusCode, fmt.Errorf("%s %s: HTTP %d: %s", method, path, resp.StatusCode, bytes.TrimSpace(raw))
	}
	if out != nil && resp.StatusCode < 300 {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp.StatusCode, err
		}
	}
	return resp.StatusCode, nil
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
