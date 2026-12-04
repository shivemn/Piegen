//go:build integration

package e2e

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shivemn/piegen/gateway/internal/api"
	"github.com/shivemn/piegen/gateway/internal/push"
	"github.com/shivemn/piegen/gateway/internal/webpush"
)

// pushService stands in for FCM: it keeps every message it is given.
type pushService struct {
	srv    *httptest.Server
	mu     sync.Mutex
	got    map[string][][]byte // endpoint path -> bodies
	status map[string]int
}

func newPushService(t *testing.T) *pushService {
	p := &pushService{got: map[string][][]byte{}, status: map[string]int{}}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		p.mu.Lock()
		defer p.mu.Unlock()
		if code := p.status[r.URL.Path]; code != 0 {
			w.WriteHeader(code)
			return
		}
		if r.Header.Get("Content-Encoding") != "aes128gcm" || !strings.HasPrefix(r.Header.Get("Authorization"), "vapid t=") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		p.got[r.URL.Path] = append(p.got[r.URL.Path], b)
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(p.srv.Close)
	return p
}

// device is one browser: its subscription and private key.
type device struct {
	path string
	sub  webpush.Subscription
	priv *ecdh.PrivateKey
}

func (e *env) newDevice(name string) device {
	k, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	rand.Read(auth)
	path := "/push/" + name
	return device{path: path, priv: k, sub: webpush.Subscription{Endpoint: e.pushes.srv.URL + path, P256dh: k.PublicKey().Bytes(), Auth: auth}}
}

// pair runs the pairing flow for usr_1 and subscribes the device.
func (e *env) pair(d device) {
	e.t.Helper()
	var link struct{ URL string }
	if code := e.as("usr_1", http.MethodPost, "/v1/push/pairings", &link); code != http.StatusCreated || !strings.Contains(link.URL, "/push/pair#code=") {
		e.t.Fatalf("pairing: %d %+v", code, link)
	}
	code := link.URL[strings.Index(link.URL, "#code=")+6:]
	if st := e.subscribe(code, d); st != http.StatusCreated {
		e.t.Fatalf("subscribe: %d", st)
	}
}

func (e *env) subscribe(code string, d device) int {
	body, _ := json.Marshal(map[string]any{"code": code, "subscription": map[string]any{
		"endpoint": d.sub.Endpoint,
		"keys":     map[string]string{"p256dh": webpush.B64.EncodeToString(d.sub.P256dh), "auth": webpush.B64.EncodeToString(d.sub.Auth)},
	}})
	resp, err := http.Post(e.gateway.URL+"/v1/push/subscriptions", "application/json", bytes.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// message waits for the n-th push to a device and decrypts it as the browser would.
func (e *env) message(d device, n int) push.Message {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		e.pushes.mu.Lock()
		got := e.pushes.got[d.path]
		e.pushes.mu.Unlock()
		if len(got) >= n {
			var m push.Message
			if err := json.Unmarshal(open(e.t, d, got[n-1]), &m); err != nil {
				e.t.Fatal(err)
			}
			return m
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("%s got %d pushes, want %d", d.path, len(got), n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// open is the browser's side of RFC 8291.
func open(t *testing.T, d device, body []byte) []byte {
	t.Helper()
	salt, idlen := body[:16], int(body[20])
	_ = binary.BigEndian.Uint32(body[16:20])
	asPub, ct := body[21:21+idlen], body[21+idlen:]
	pub, err := ecdh.P256().NewPublicKey(asPub)
	if err != nil {
		t.Fatal(err)
	}
	shared, _ := d.priv.ECDH(pub)
	info := append(append([]byte("WebPush: info\x00"), d.sub.P256dh...), asPub...)
	ikm, _ := hkdf.Key(sha256.New, shared, d.sub.Auth, string(info), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	pt, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		t.Fatalf("the browser could not decrypt the push: %v", err)
	}
	return pt[:len(pt)-1]
}

// link calls an approval-link route with a token.
func (e *env) link(method, intentID, action, token string, out any) int {
	e.t.Helper()
	path := "/v1/approval-links/" + intentID
	if action != "" {
		path += "/" + action
	}
	r, _ := http.NewRequest(method, e.gateway.URL+path, nil)
	r.Header.Set("Piegen-Approval-Token", token)
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

func errCode(e *env, method, id, action, token string) (int, string) {
	var body struct{ Error string }
	code := e.link(method, id, action, token, &body)
	return code, body.Error
}

func TestPairingCodeWorksOnce(t *testing.T) {
	e := setup(t)
	var link struct{ URL string }
	e.as("usr_1", http.MethodPost, "/v1/push/pairings", &link)
	code := link.URL[strings.Index(link.URL, "#code=")+6:]
	phone, laptop := e.newDevice("phone"), e.newDevice("laptop")
	if st := e.subscribe(code, phone); st != http.StatusCreated {
		t.Fatalf("first use: %d", st)
	}
	if st := e.subscribe(code, laptop); st != http.StatusForbidden {
		t.Fatalf("second use of the code: %d", st)
	}
	if st := e.subscribe("made-up", laptop); st != http.StatusForbidden {
		t.Fatalf("made-up code: %d", st)
	}
	// Endpoints must be push services: the gateway must not post anywhere a browser says.
	e.as("usr_1", http.MethodPost, "/v1/push/pairings", &link)
	evil := laptop
	evil.sub.Endpoint = "https://169.254.169.254/latest/meta-data"
	if st := e.subscribe(link.URL[strings.Index(link.URL, "#code=")+6:], evil); st != http.StatusUnprocessableEntity {
		t.Fatalf("metadata endpoint: %d", st)
	}
	// Pairing needs the user's signature; agents can't pair themselves.
	if st := e.signed(e.agentID, e.key, http.MethodPost, "/v1/push/pairings", nil, &struct{}{}); st == http.StatusCreated {
		t.Fatal("an agent created a pairing")
	}
}

func TestPushApprovalEndToEnd(t *testing.T) {
	e := setup(t)
	phone := e.newDevice("phone")
	e.pair(phone)
	p := e.park("order-1")

	m := e.message(phone, 1)
	if m.IntentID != p.ID || m.Title != "Approve ₹600.00 to dairy@ybl?" || !strings.HasPrefix(m.URL, "/approve/"+p.ID+"#t=") ||
		len(m.Token) < 40 || m.Reasons[0] != "over_approval_threshold" {
		t.Fatalf("message %+v", m)
	}
	// The push service relays ciphertext only.
	e.pushes.mu.Lock()
	raw := e.pushes.got[phone.path][0]
	e.pushes.mu.Unlock()
	if bytes.Contains(raw, []byte(m.Token)) || bytes.Contains(raw, []byte("dairy")) {
		t.Fatal("the push service could read the message")
	}

	// Looking does not use the link up.
	for range 2 {
		var a api.ApprovalJSON
		if code := e.link(http.MethodGet, p.ID, "", m.Token, &a); code != http.StatusOK || a.Amount != "₹600.00" {
			t.Fatalf("view: %d %+v", code, a)
		}
	}
	var out api.IntentJSON
	if code := e.link(http.MethodPost, p.ID, "approve", m.Token, &out); code != http.StatusOK || (out.State != "submitted" && out.State != "settled") {
		t.Fatalf("approve: %d %+v", code, out)
	}
	e.waitFor(p.ID, "settled")
	var a api.ApprovalJSON
	e.as("usr_1", http.MethodGet, "/v1/approvals/"+p.ID, &a)
	if a.Status != "approved" || a.DecidedVia != "push" {
		t.Fatalf("approval %+v", a)
	}

	// Task 29's bar, part 1: a reused token is refused, whatever it asks.
	for _, action := range []string{"approve", "deny"} {
		if code, why := errCode(e, http.MethodPost, p.ID, action, m.Token); code != http.StatusConflict || why != "link_used" {
			t.Fatalf("reused for %s: %d %s", action, code, why)
		}
	}
	if code, why := errCode(e, http.MethodGet, p.ID, "", m.Token); code != http.StatusConflict || why != "link_used" {
		t.Fatalf("reused to view: %d %s", code, why)
	}
}

// Task 29's bar, part 2: a stale token is refused and nothing moves.
func TestStaleTokenIsRefused(t *testing.T) {
	e := setup(t)
	phone := e.newDevice("phone")
	e.pair(phone)
	p := e.park("order-1")
	m := e.message(phone, 1)

	exec(t, e.db, `ALTER TABLE approval_tokens DISABLE TRIGGER USER`)
	exec(t, e.db, `UPDATE approval_tokens SET created_at = now() - interval '20 minutes', expires_at = now() - interval '1 second'`)
	exec(t, e.db, `ALTER TABLE approval_tokens ENABLE TRIGGER USER`)
	if code, why := errCode(e, http.MethodPost, p.ID, "approve", m.Token); code != http.StatusGone || why != "link_expired" {
		t.Fatalf("stale token: %d %s", code, why)
	}
	if got := e.get(p.ID); got.State != "pending_approval" {
		t.Fatalf("state %s", got.State)
	}
	e.budget(0, 60000)
}

// An approval that expired makes every link to it stale, even one whose
// own expiry has not passed on the clock yet.
func TestLinksToAnExpiredApprovalAreRefused(t *testing.T) {
	e := setup(t)
	phone := e.newDevice("phone")
	e.pair(phone)
	p := e.park("order-1")
	m := e.message(phone, 1)
	exec(t, e.db, `ALTER TABLE approvals DISABLE TRIGGER USER`)
	exec(t, e.db, `UPDATE approvals SET status = 'expired', decided_at = now(), decided_via = 'expiry' WHERE intent_id = $1`, p.ID)
	exec(t, e.db, `ALTER TABLE approvals ENABLE TRIGGER USER`)
	if code, why := errCode(e, http.MethodPost, p.ID, "approve", m.Token); code != http.StatusGone || why != "approval_expired" {
		t.Fatalf("link to expired approval: %d %s", code, why)
	}
}

func TestTokensAreBoundToTheirPayment(t *testing.T) {
	e := setup(t)
	phone := e.newDevice("phone")
	e.pair(phone)
	a := e.park("order-1")
	b := e.park("order-2")
	ma := e.message(phone, 1)
	if code, why := errCode(e, http.MethodPost, b.ID, "approve", ma.Token); code != http.StatusNotFound || why != "link_unknown" {
		t.Fatalf("token of %s used on %s: %d %s", a.ID, b.ID, code, why)
	}
	if code, why := errCode(e, http.MethodPost, a.ID, "approve", "not-a-token"); code != http.StatusNotFound || why != "link_unknown" {
		t.Fatalf("made-up token: %d %s", code, why)
	}
	if code, _ := errCode(e, http.MethodPost, a.ID, "approve", ""); code != http.StatusNotFound {
		t.Fatalf("no token: %d", code)
	}
}

func TestEveryDeviceGetsItsOwnLink(t *testing.T) {
	e := setup(t)
	phone, laptop := e.newDevice("phone"), e.newDevice("laptop")
	e.pair(phone)
	e.pair(laptop)
	p := e.park("order-1")
	mp, ml := e.message(phone, 1), e.message(laptop, 1)
	if mp.Token == ml.Token {
		t.Fatal("two devices share a token")
	}
	if code := e.link(http.MethodPost, p.ID, "deny", ml.Token, nil); code != http.StatusOK {
		t.Fatalf("deny from the laptop: %d", code)
	}
	if code, why := errCode(e, http.MethodPost, p.ID, "approve", mp.Token); code != http.StatusConflict || why != "already_decided" {
		t.Fatalf("the phone's link after the laptop decided: %d %s", code, why)
	}
	e.budget(0, 0)
}

func TestGoneSubscriptionsAreDropped(t *testing.T) {
	e := setup(t)
	phone := e.newDevice("phone")
	e.pair(phone)
	e.pushes.mu.Lock()
	e.pushes.status[phone.path] = http.StatusGone
	e.pushes.mu.Unlock()
	e.park("order-1")
	deadline := time.Now().Add(5 * time.Second)
	for {
		var n int
		e.db.QueryRow(`SELECT count(*) FROM push_subscriptions`).Scan(&n)
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("a gone subscription was kept")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
