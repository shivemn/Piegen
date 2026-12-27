//go:build integration

// Package e2e runs a payment through the whole gateway: signed HTTP request,
// decision pipeline, Postgres, Redis budget, rail submit and the rail's
// signed webhook, to "settled".
//
//	PIEGEN_TEST_DATABASE_URL=postgres://piegen:piegen@localhost:5432/piegen_test?sslmode=disable \
//	  go test -tags integration ./gateway/internal/e2e
//
// By default the rail is an in-test fake that behaves like the simulator. To
// use a running simulator instead, start it with
// PIEGEN_WEBHOOK_URL=http://127.0.0.1:18080/v1/rail/webhooks and
// PIEGEN_WEBHOOK_SECRET=e2e-webhook-secret-0123, then set
// PIEGEN_TEST_RAILSIM_URL (e.g. http://127.0.0.1:8090).
//
// The parity suite (rails_parity_integration_test.go) runs the same
// payments on the simulator and on Razorpay: a fake of Razorpay's test mode
// by default. Provider test mode requires PIEGEN_TEST_RAZORPAY=on and
// explicit PIEGEN_TEST_RAZORPAY_KEY_ID and PIEGEN_TEST_RAZORPAY_KEY_SECRET.
package e2e

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/redis/go-redis/v9"

	"github.com/shivemn/piegen/gateway/db"
	"github.com/shivemn/piegen/gateway/internal/api"
	"github.com/shivemn/piegen/gateway/internal/approvals"
	"github.com/shivemn/piegen/gateway/internal/auth"
	"github.com/shivemn/piegen/gateway/internal/budget"
	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/fatigue"
	"github.com/shivemn/piegen/gateway/internal/intents"
	"github.com/shivemn/piegen/gateway/internal/mandates"
	"github.com/shivemn/piegen/gateway/internal/migrate"
	"github.com/shivemn/piegen/gateway/internal/payments"
	"github.com/shivemn/piegen/gateway/internal/pipeline"
	"github.com/shivemn/piegen/gateway/internal/policy"
	"github.com/shivemn/piegen/gateway/internal/push"
	"github.com/shivemn/piegen/gateway/internal/rail"
	"github.com/shivemn/piegen/gateway/internal/rail/railsim"
	"github.com/shivemn/piegen/gateway/internal/rail/razorpay"
	"github.com/shivemn/piegen/gateway/internal/rail/razorpay/checkout"
	"github.com/shivemn/piegen/gateway/internal/rail/razorpay/razorpaytest"
	"github.com/shivemn/piegen/gateway/internal/receipt"
	"github.com/shivemn/piegen/gateway/internal/reversal"
	"github.com/shivemn/piegen/gateway/internal/risk"
	"github.com/shivemn/piegen/gateway/internal/stepup"
	"github.com/shivemn/piegen/gateway/internal/store"
	"github.com/shivemn/piegen/gateway/internal/webpush"
)

const webhookSecret = "e2e-webhook-secret-0123"

type env struct {
	t         *testing.T
	db        *sql.DB
	redis     *miniredis.Miniredis
	budgets   *budget.Budgets
	decider   *pipeline.Pipeline
	payments  *payments.Service
	reversals *reversal.Service
	rail      *railSwitches // nil with a live simulator
	pushes    *pushService
	gateway   *httptest.Server
	agentID   string
	key       ed25519.PrivateKey
	users     map[string]ed25519.PrivateKey // usr_1 owns the mandate; usr_2 does not
	nonce     atomic.Int64
	live      bool // a real simulator, not the fake
	railAddr  string
	on        railKind
	patience  time.Duration // how long waitFor waits
}

// railKind is the rail a test env pays over.
type railKind string

const (
	onRailsim      railKind = "railsim"           // the simulator (a fake of it, or PIEGEN_TEST_RAILSIM_URL)
	onRazorpay     railKind = "razorpay"          // a fake of Razorpay's test mode, paid server to server
	onCheckout     railKind = "razorpay-checkout" // the same fake, paid through Payment Links and checkout
	onRazorpayLive railKind = "razorpay-live"     // Razorpay's test mode itself
)

// railMerchants are the mandate's payees as Razorpay merchants. nobody@ybl
// is in the mandate but not on the rail.
var railMerchants = []rail.Payee{{VPA: "dairy@ybl", Name: "Dairy", Category: "groceries"},
	{VPA: "pharmacy@okhdfc", Name: "Pharmacy", Category: "pharmacy"}}

func (e *env) railURL() string { return e.railAddr }

func setup(t *testing.T) *env {
	t.Helper()
	return setupOn(t, onRailsim)
}

func setupOn(t *testing.T, on railKind) *env {
	t.Helper()
	ctx := context.Background()
	url := os.Getenv("PIEGEN_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PIEGEN_TEST_DATABASE_URL not set")
	}
	conn, err := sql.Open("pgx", url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	ms, err := migrate.ParseMigrations(db.Migrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrate.Migrate(ctx, conn, ms); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = migrate.Rollback(context.Background(), conn, ms, len(ms)) })

	pub, key, _ := ed25519.GenerateKey(nil)
	users := map[string]ed25519.PrivateKey{}
	for _, id := range []string{"usr_1", "usr_2"} {
		upub, ukey, _ := ed25519.GenerateKey(nil)
		users[id] = ukey
		exec(t, conn, `INSERT INTO users (id, name, public_key) VALUES ($1, $1, $2)`, id, []byte(upub))
	}
	exec(t, conn, `INSERT INTO agents (id, user_id, name, public_key) VALUES ('agt_shopper', 'usr_1', 'shopper', $1)`, []byte(pub))
	// ₹2,000 a week, ₹800 a payment, approval above ₹500.
	exec(t, conn, `INSERT INTO mandates (id, version, user_id, agent_id, purpose, total_cap_paise, per_txn_cap_paise,
		approval_threshold_paise, allowed_payees, valid_from, valid_until, signature)
		VALUES ('man_weekly01', 1, 'usr_1', 'agt_shopper', 'groceries', 200000, 80000, 50000,
		'{dairy@ybl,pharmacy@okhdfc,nobody@ybl}', now() - interval '1 hour', now() + interval '7 days', decode(repeat('33', 64), 'hex'))`)

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { rdb.Close() })
	budgets := budget.New(rdb, budget.Config{RateLimit: 30}) // room for the kill switch test's ten payments
	engine, err := policy.New(ctx)
	if err != nil {
		t.Fatal(err)
	}

	signer, err := receipt.NewSigner(bytes.Repeat([]byte{9}, 32))
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, db: conn, redis: mr, budgets: budgets, agentID: "agt_shopper", key: key, users: users,
		on: on, patience: 5 * time.Second}
	gw := httptest.NewUnstartedServer(nil)

	var r interface {
		rail.Rail
		rail.Refunder
	}
	var simHook *railsim.Webhook
	var rzpHook *razorpay.Webhook
	switch on {
	case onRailsim:
		railURL := os.Getenv("PIEGEN_TEST_RAILSIM_URL")
		if railURL != "" {
			e.live = true
			gw.Listener.Close()
			l, err := net.Listen("tcp", "127.0.0.1:18080")
			if err != nil {
				t.Fatal(err)
			}
			gw.Listener = l
		} else {
			e.rail = &railSwitches{}
			railURL = fakeRail(t, func() string { return gw.URL }, e.rail)
		}
		e.railAddr = railURL
		r = &railsim.Client{BaseURL: railURL}
		simHook = &railsim.Webhook{Secret: []byte(webhookSecret)}
	case onRazorpay, onCheckout:
		f := razorpaytest.New(t)
		f.WebhookURL = func() string { return gw.URL + "/v1/rail/razorpay/webhooks" }
		c := &razorpay.Client{KeyID: razorpaytest.Key, KeySecret: razorpaytest.Secret, BaseURL: f.URL,
			Merchants: railMerchants, Wait: -1}
		if on == onCheckout {
			c.Checkout = razorpaytest.Payer{}
		}
		r = c
		rzpHook = &razorpay.Webhook{Secret: []byte(f.WebhookSecret), Client: c}
	case onRazorpayLive:
		if os.Getenv("PIEGEN_TEST_RAZORPAY") != "on" {
			t.Skip("external provider tests disabled")
		}
		id, secret := os.Getenv("PIEGEN_TEST_RAZORPAY_KEY_ID"), os.Getenv("PIEGEN_TEST_RAZORPAY_KEY_SECRET")
		if id == "" || secret == "" {
			t.Fatal("external tests require explicit PIEGEN_TEST_RAZORPAY_KEY_ID and PIEGEN_TEST_RAZORPAY_KEY_SECRET")
		}
		if len(id) < 9 || id[:9] != "rzp_test_" {
			t.Fatal("PIEGEN_TEST_RAZORPAY_KEY_ID must be a test-mode key")
		}
		// No webhooks reach a test on this machine: the client polls. Payments
		// go through checkout in headless Chrome, unless the account has
		// server-to-server payments (PIEGEN_TEST_RAZORPAY_FLOW=s2s).
		c := &razorpay.Client{KeyID: id, KeySecret: secret, Merchants: railMerchants, Wait: 20 * time.Second, Poll: time.Second}
		if os.Getenv("PIEGEN_TEST_RAZORPAY_FLOW") != "s2s" {
			pay := &checkout.Payer{Visible: os.Getenv("PIEGEN_TEST_CHECKOUT_VISIBLE") == "1"}
			if testing.Verbose() {
				pay.Log = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
			}
			c.Checkout = pay
		}
		r = c
		e.patience = 60 * time.Second
	}

	svc := &payments.Service{Rail: r, Store: store.Payments{DB: conn},
		Budget: budgets, PayerVPA: "user@piegen"}
	pins := &stepup.Service{Store: store.Users{DB: conn}, Iterations: 1000} // cheap hashes for tests
	approvalsSvc := &approvals.Service{Store: store.Approvals{DB: conn}, Payments: svc, Budget: budgets, PINs: pins}
	guard := fatigue.Guard{Client: rdb, Limit: 3}
	vapid, _, _ := webpush.GenerateVAPID()
	e.pushes = newPushService(t)
	pushSvc := &push.Service{Store: store.Push{DB: conn}, Approvals: approvalsSvc, Owners: store.Agents{DB: conn}, PublicURL: "http://piegen.test",
		Sender: &webpush.Sender{VAPID: vapid, Subject: "mailto:test@piegen.test", Hosts: []string{"127.0.0.1"}}}
	e.payments = svc
	revStore := store.Reversals{DB: conn}
	e.reversals = &reversal.Service{Store: revStore, Rail: r, RailName: r.Name(), Budget: budgets,
		Agents: revStore, Holds: budgets, Alerts: pushSvc, Backoff: 20 * time.Millisecond, Grace: 50 * time.Millisecond, Wait: time.Second}
	var railHook, razorpayHook http.Handler
	if simHook != nil {
		simHook.Apply, simHook.ApplyRefund = svc.Apply, e.reversals.ApplyRefund
		railHook = simHook
	}
	if rzpHook != nil {
		rzpHook.Apply, rzpHook.ApplyRefund = svc.Apply, e.reversals.ApplyRefund
		razorpayHook = rzpHook
	}
	e.decider = &pipeline.Pipeline{Agents: store.Agents{DB: conn}, Mandates: store.Mandates{DB: conn}, Policy: engine,
		Budget: budgets, Risk: risk.None{}, Fatigue: guard,
		// Approving over ₹700 needs the PIN (the mandate's threshold is ₹500, its cap ₹800).
		Recorder: store.Decisions{DB: conn, StepUpAbove: domain.Rupees(700)}}
	gw.Config.Handler = api.Handler(api.Deps{
		Verifier:        &auth.Verifier{Keys: store.Keys{DB: conn}, Nonces: auth.RedisNonces{Client: rdb}},
		Mandates:        &mandates.Service{Store: store.Mandates{DB: conn}},
		Intents:         &intents.Service{Store: store.Intents{DB: conn}},
		Decider:         e.decider,
		Payments:        svc,
		RailWebhook:     railHook,
		RazorpayWebhook: razorpayHook,
		Receipts:        signer,
		Approvals:       approvalsSvc,
		PINs:            pins,
		Agents:          agentAdmin{store.Agents{DB: conn}, guard},
		Push:            pushSvc,
		PushKey:         vapid.PublicKey(),
		Reversals:       e.reversals,
		AgentMandates:   store.Mandates{DB: conn},
		Budgets:         budgets,
		Lists:           store.Lists{DB: conn},
		Ledger:          store.Ledger{DB: conn},
	})
	gw.Start()
	t.Cleanup(gw.Close)
	e.gateway = gw
	return e
}

func exec(t *testing.T, conn *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

// pay sends a signed POST /v1/intents.
func (e *env) pay(payee string, paise int64, key string) (int, api.IntentJSON) {
	e.t.Helper()
	body, _ := json.Marshal(map[string]any{"mandate_id": "man_weekly01", "payee_vpa": payee,
		"amount_paise": paise, "idempotency_key": key, "purpose": "weekly shop"})
	return e.call(http.MethodPost, "/v1/intents", body)
}

func (e *env) get(id string) api.IntentJSON {
	e.t.Helper()
	_, out := e.call(http.MethodGet, "/v1/intents/"+id, nil)
	return out
}

func (e *env) call(method, path string, body []byte) (int, api.IntentJSON) {
	e.t.Helper()
	var out api.IntentJSON
	code := e.signed(e.agentID, e.key, method, path, body, &out)
	return code, out
}

// signed sends a request signed by any principal and decodes the reply into out.
func (e *env) signed(id string, key ed25519.PrivateKey, method, path string, body []byte, out any) int {
	e.t.Helper()
	r, _ := http.NewRequest(method, e.gateway.URL+path, bytes.NewReader(body))
	if err := auth.SignRequest(r, id, key, time.Now(), "e2e-nonce-"+strconv.FormatInt(1e6+e.nonce.Add(1), 10)); err != nil {
		e.t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	_ = json.NewDecoder(resp.Body).Decode(out)
	return resp.StatusCode
}

// final are the states a payment doesn't leave (settled only by undo).
var final = map[string]bool{"denied": true, "failed": true, "settled": true, "reversed": true, "expired": true}

// waitFor polls until the payment reaches state.
func (e *env) waitFor(id, state string) api.IntentJSON {
	e.t.Helper()
	deadline := time.Now().Add(e.patience)
	for {
		got := e.get(id)
		if got.State == state {
			return got
		}
		if final[got.State] && !(got.State == "settled" && state == "reversed") {
			e.t.Fatalf("%s ended %s, want %s", id, got.State, state)
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("%s is %s, want %s", id, got.State, state)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (e *env) ledger(id string) []string {
	e.t.Helper()
	rows, err := e.db.Query(`SELECT event FROM ledger WHERE intent_id = $1 ORDER BY seq`, id)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var evs []string
	for rows.Next() {
		var ev string
		rows.Scan(&ev)
		evs = append(evs, ev)
	}
	return evs
}

func (e *env) budget(spent, held int64) {
	e.t.Helper()
	s, h, err := e.budgets.State(context.Background(), "man_weekly01")
	if err != nil || s != domain.Money(spent) || h != domain.Money(held) {
		e.t.Fatalf("budget spent %d held %d, want %d and %d (%v)", s, h, spent, held, err)
	}
}

func TestPaymentSettlesEndToEnd(t *testing.T) {
	e := setup(t)

	code, out := e.pay("dairy@ybl", 12000, "order-1")
	if code != http.StatusCreated || out.Decision == nil || out.Decision.Verdict != "allow" {
		t.Fatalf("pay: %d %+v", code, out)
	}
	if out.State != "submitted" && out.State != "settled" {
		t.Fatalf("state after pay: %s", out.State)
	}
	got := e.waitFor(out.ID, "settled")
	if got.RailTxnID == "" {
		t.Fatal("no rail transaction id")
	}
	if evs := e.ledger(out.ID); len(evs) != 1 || evs[0] != "settled" {
		t.Fatalf("ledger %v", evs)
	}
	e.budget(12000, 0)

	// A retry returns the same payment; nothing is paid twice.
	code, again := e.pay("dairy@ybl", 12000, "order-1")
	if code != http.StatusOK || again.ID != out.ID || again.State != "settled" {
		t.Fatalf("retry: %d %+v", code, again)
	}
	e.budget(12000, 0)
}

func TestRailRejectionEndToEnd(t *testing.T) {
	e := setup(t)
	code, out := e.pay("nobody@ybl", 5000, "order-2") // allowed by the mandate, unknown to the bank
	if code != http.StatusCreated || out.State != "failed" {
		t.Fatalf("pay: %d %+v", code, out)
	}
	if evs := e.ledger(out.ID); len(evs) != 1 || evs[0] != "failed" {
		t.Fatalf("ledger %v", evs)
	}
	e.budget(0, 0)
}

func TestAsyncFailureEndToEnd(t *testing.T) {
	e := setup(t)
	if e.live {
		t.Skip("the live simulator needs fault injection for this; covered by the fake")
	}
	_, out := e.pay("pharmacy@okhdfc", 9000, "order-3")
	e.waitFor(out.ID, "failed")
	e.budget(0, 0)
}

func TestApprovalAndDenyNeverReachTheRail(t *testing.T) {
	e := setup(t)
	_, big := e.pay("dairy@ybl", 60000, "order-4")
	_, scam := e.pay("refund@scam", 100, "order-5")
	if big.State != "pending_approval" || big.RailTxnID != "" {
		t.Fatalf("big: %+v", big)
	}
	if scam.State != "denied" || scam.Decision.Reasons[0] != "payee_not_in_mandate" {
		t.Fatalf("scam: %+v", scam)
	}
	e.budget(0, 60000)
	var ok bool
	if err := e.db.QueryRow(`SELECT ledger_first_broken_seq() IS NULL`).Scan(&ok); err != nil || !ok {
		t.Fatalf("ledger chain intact: %v %v", ok, err)
	}
}

// railSwitches inject faults into the fake rail.
type railSwitches struct {
	down         atomic.Bool  // /pay, /txn and /refund answer 503
	dropWebhooks atomic.Bool  // settle, but never tell the gateway
	failRefunds  atomic.Int32 // this many refunds fail (REFUND_DECLINED) before they work again
	refunds      atomic.Int32 // refunds asked for (new ones, not repeats)
}

// fakeRail behaves like the simulator: dedupes on client_ref, rejects
// unknown payees, settles after a short delay and posts a signed webhook.
// pharmacy@okhdfc always fails, like an injected fault.
func fakeRail(t *testing.T, gatewayURL func() string, sw *railSwitches) string {
	t.Helper()
	var mu sync.Mutex
	txns := map[string]map[string]any{}
	byRef := map[string]string{}
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)

	post := func(evID, typ string, data []byte) {
		if sw.dropWebhooks.Load() {
			return
		}
		ev, _ := json.Marshal(map[string]any{"id": evID, "type": typ, "created_at": time.Now(), "data": json.RawMessage(data)})
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		m := hmac.New(sha256.New, []byte(webhookSecret))
		m.Write([]byte(ts + "."))
		m.Write(ev)
		req, _ := http.NewRequest(http.MethodPost, gatewayURL()+"/v1/rail/webhooks", bytes.NewReader(ev))
		req.Header.Set(railsim.SignatureHeader, "t="+ts+",v1="+hex.EncodeToString(m.Sum(nil)))
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /pay", func(w http.ResponseWriter, r *http.Request) {
		if sw.down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		ref, payee := req["client_ref"].(string), req["payee_vpa"].(string)
		if payee == "nobody@ybl" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"code":"UNKNOWN_PAYEE","message":"not a registered payee"}`))
			return
		}
		mu.Lock()
		if id, ok := byRef[ref]; ok {
			b, _ := json.Marshal(txns[id])
			mu.Unlock()
			_, _ = w.Write(b)
			return
		}
		id := fmt.Sprintf("txn_%d", len(txns)+1)
		txn := map[string]any{"id": id, "client_ref": ref, "payee_vpa": payee, "amount_paise": req["amount_paise"], "status": "PENDING"}
		txns[id], byRef[ref] = txn, id
		b, _ := json.Marshal(txn)
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write(b)

		wg.Add(1)
		go func() {
			defer wg.Done()
			time.Sleep(30 * time.Millisecond)
			mu.Lock()
			status, typ := "SUCCESS", "payment.succeeded"
			if payee == "pharmacy@okhdfc" {
				status, typ = "FAILURE", "payment.failed"
				txns[id]["failure_code"] = "BANK_DECLINED"
			}
			txns[id]["status"] = status
			data, _ := json.Marshal(txns[id])
			mu.Unlock()
			post("evt_"+id, typ, data)
		}()
	})
	refunds := map[string]map[string]any{}
	refundByRef := map[[2]string]string{}
	mux.HandleFunc("POST /refund", func(w http.ResponseWriter, r *http.Request) {
		if sw.down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		txnID, ref := req["txn_id"].(string), req["client_ref"].(string)
		mu.Lock()
		if id, ok := refundByRef[[2]string{txnID, ref}]; ok {
			b, _ := json.Marshal(refunds[id])
			mu.Unlock()
			_, _ = w.Write(b)
			return
		}
		txn, ok := txns[txnID]
		committed := 0.0
		for _, rf := range refunds {
			if rf["txn_id"] == txnID && rf["status"] != "FAILURE" {
				committed += rf["amount_paise"].(float64)
			}
		}
		if !ok || txn["status"] != "SUCCESS" || committed+req["amount_paise"].(float64) > txn["amount_paise"].(float64) {
			mu.Unlock()
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"code":"REFUND_NOT_ALLOWED","message":"not settled, or already refunded"}`))
			return
		}
		id := fmt.Sprintf("rfd_%d", len(refunds)+1)
		rf := map[string]any{"id": id, "client_ref": ref, "txn_id": txnID, "amount_paise": req["amount_paise"], "status": "PENDING"}
		refunds[id], refundByRef[[2]string{txnID, ref}] = rf, id
		sw.refunds.Add(1)
		b, _ := json.Marshal(rf)
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write(b)

		wg.Add(1)
		go func() {
			defer wg.Done()
			time.Sleep(30 * time.Millisecond)
			mu.Lock()
			typ := "refund.succeeded"
			if sw.failRefunds.Add(-1) >= 0 {
				rf["status"], rf["failure_code"], typ = "FAILURE", "REFUND_DECLINED", "refund.failed"
			} else {
				sw.failRefunds.Store(0)
				rf["status"], rf["bank_reference"] = "SUCCESS", "777766665555"
			}
			data, _ := json.Marshal(rf)
			mu.Unlock()
			post("evt_"+id, typ, data)
		}()
	})
	mux.HandleFunc("GET /refund/{id}", func(w http.ResponseWriter, r *http.Request) {
		if sw.down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		rf, ok := refunds[r.PathValue("id")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(rf)
	})
	mux.HandleFunc("GET /txn/{id}", func(w http.ResponseWriter, r *http.Request) {
		if sw.down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		txn, ok := txns[r.PathValue("id")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(txn)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

type agentAdmin struct {
	store.Agents
	guard fatigue.Guard
}

func (a agentAdmin) ResetFatigue(ctx context.Context, agentID string) error {
	return a.guard.Reset(ctx, agentID)
}
