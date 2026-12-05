package auth

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var t0 = time.Unix(1_764_756_000, 0)

type keys map[string]Principal

func (k keys) LookupKey(_ context.Context, id string) (Principal, error) {
	p, ok := k[id]
	if !ok {
		return Principal{}, ErrUnknownKey
	}
	return p, nil
}

type fixture struct {
	agentKey, userKey ed25519.PrivateKey
	verifier          *Verifier
	nonces            *MemoryNonces
	now               time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	agentPub, agentKey, _ := ed25519.GenerateKey(nil)
	userPub, userKey, _ := ed25519.GenerateKey(nil)
	revokedPub, _, _ := ed25519.GenerateKey(nil)
	f := &fixture{agentKey: agentKey, userKey: userKey, now: t0}
	f.nonces = &MemoryNonces{Now: func() time.Time { return f.now }}
	f.verifier = &Verifier{
		Keys: keys{
			"agt_1":       {Kind: KindAgent, ID: "agt_1", UserID: "usr_1", PublicKey: agentPub},
			"usr_1":       {Kind: KindUser, ID: "usr_1", UserID: "usr_1", PublicKey: userPub},
			"agt_revoked": {Kind: KindAgent, ID: "agt_revoked", UserID: "usr_1", PublicKey: revokedPub, Revoked: true},
		},
		Nonces: f.nonces,
		Now:    func() time.Time { return f.now },
	}
	return f
}

var nonceSeq atomic.Int64

func freshNonce() string { return "nonce-" + strconv.FormatInt(1_000_000_000+nonceSeq.Add(1), 10) }

func signed(t *testing.T, method, uri, body, keyID string, key ed25519.PrivateKey, at time.Time) *http.Request {
	t.Helper()
	r := httptest.NewRequest(method, uri, strings.NewReader(body))
	if err := SignRequest(r, keyID, key, at, freshNonce()); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestValidRequestVerifies(t *testing.T) {
	f := newFixture(t)
	r := signed(t, http.MethodPost, "/v1/intents?dry_run=1", `{"amount_paise":45000}`, "agt_1", f.agentKey, t0)
	p, body, err := f.verifier.Verify(r)
	if err != nil {
		t.Fatal(err)
	}
	if p.ID != "agt_1" || p.Kind != KindAgent || p.UserID != "usr_1" || string(body) != `{"amount_paise":45000}` {
		t.Fatalf("got %+v %q", p, body)
	}
}

// Task 13's done-criterion: tampered and replayed requests are rejected.
func TestTamperedRequestsAreRejected(t *testing.T) {
	f := newFixture(t)
	tamper := map[string]func(r *http.Request){
		"body changed": func(r *http.Request) {
			r.Body = io.NopCloser(strings.NewReader(`{"amount_paise":4500000}`))
		},
		"method changed":   func(r *http.Request) { r.Method = http.MethodPut },
		"path changed":     func(r *http.Request) { r.URL.Path = "/v1/agents/agt_1/contain"; r.RequestURI = "" },
		"query changed":    func(r *http.Request) { r.URL.RawQuery = "dry_run=0" },
		"timestamp moved":  func(r *http.Request) { r.Header.Set(HeaderTimestamp, strconv.FormatInt(t0.Unix()+1, 10)) },
		"nonce changed":    func(r *http.Request) { r.Header.Set(HeaderNonce, "another-nonce-0000001") },
		"claims other key": func(r *http.Request) { r.Header.Set(HeaderKeyID, "usr_1") },
		"signature flipped": func(r *http.Request) {
			sig, _ := base64.StdEncoding.DecodeString(r.Header.Get(HeaderSignature))
			sig[10] ^= 1
			r.Header.Set(HeaderSignature, base64.StdEncoding.EncodeToString(sig))
		},
	}
	for name, change := range tamper {
		t.Run(name, func(t *testing.T) {
			r := signed(t, http.MethodPost, "/v1/intents?dry_run=1", `{"amount_paise":45000}`, "agt_1", f.agentKey, t0)
			change(r)
			if _, _, err := f.verifier.Verify(r); err != ErrBadSignature {
				t.Fatalf("err = %v, want bad_signature", err)
			}
		})
	}
}

func TestReplayIsRejected(t *testing.T) {
	f := newFixture(t)
	r := signed(t, http.MethodPost, "/v1/intents", `{}`, "agt_1", f.agentKey, t0)
	headers := r.Header.Clone()

	if _, _, err := f.verifier.Verify(r); err != nil {
		t.Fatal(err)
	}
	again := httptest.NewRequest(http.MethodPost, "/v1/intents", strings.NewReader(`{}`))
	again.Header = headers
	if _, _, err := f.verifier.Verify(again); err != ErrReplay {
		t.Fatalf("replay: %v", err)
	}

	// After the nonce expires the timestamp is stale anyway: a captured
	// request is never usable again.
	f.now = t0.Add(11 * time.Minute)
	late := httptest.NewRequest(http.MethodPost, "/v1/intents", strings.NewReader(`{}`))
	late.Header = headers
	if _, _, err := f.verifier.Verify(late); err != ErrStale {
		t.Fatalf("late replay: %v", err)
	}
}

// Fifty copies of one request sent at once: exactly one gets through.
func TestConcurrentReplayLetsOneThrough(t *testing.T) {
	f := newFixture(t)
	orig := signed(t, http.MethodPost, "/v1/intents", `{}`, "agt_1", f.agentKey, t0)

	var ok atomic.Int32
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := httptest.NewRequest(http.MethodPost, "/v1/intents", strings.NewReader(`{}`))
			r.Header = orig.Header.Clone()
			if _, _, err := f.verifier.Verify(r); err == nil {
				ok.Add(1)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 1 {
		t.Fatalf("%d copies accepted, want 1", ok.Load())
	}
}

func TestOtherRefusals(t *testing.T) {
	f := newFixture(t)
	_, otherKey, _ := ed25519.GenerateKey(nil)

	tests := []struct {
		name string
		req  func() *http.Request
		want *Error
	}{
		{"no headers", func() *http.Request { return httptest.NewRequest(http.MethodPost, "/v1/intents", nil) }, ErrMissing},
		{"too old", func() *http.Request {
			return signed(t, http.MethodPost, "/v1/intents", `{}`, "agt_1", f.agentKey, t0.Add(-6*time.Minute))
		}, ErrStale},
		{"from the future", func() *http.Request {
			return signed(t, http.MethodPost, "/v1/intents", `{}`, "agt_1", f.agentKey, t0.Add(6*time.Minute))
		}, ErrStale},
		{"unknown agent", func() *http.Request {
			return signed(t, http.MethodPost, "/v1/intents", `{}`, "agt_ghost", f.agentKey, t0)
		}, ErrUnknownKey},
		{"unknown prefix", func() *http.Request {
			return signed(t, http.MethodPost, "/v1/intents", `{}`, "svc_1", f.agentKey, t0)
		}, ErrMissing},
		{"signed with the wrong key", func() *http.Request {
			return signed(t, http.MethodPost, "/v1/intents", `{}`, "agt_1", otherKey, t0)
		}, ErrBadSignature},
		{"revoked agent", func() *http.Request {
			return signed(t, http.MethodPost, "/v1/intents", `{}`, "agt_revoked", otherKey, t0)
		}, ErrRevoked},
		{"short nonce", func() *http.Request {
			r := httptest.NewRequest(http.MethodPost, "/v1/intents", strings.NewReader(`{}`))
			_ = SignRequest(r, "agt_1", f.agentKey, t0, "short")
			return r
		}, ErrMissing},
		{"body over 64 KiB", func() *http.Request {
			return signed(t, http.MethodPost, "/v1/intents", strings.Repeat("x", MaxBody+1), "agt_1", f.agentKey, t0)
		}, ErrBodyTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, _, err := f.verifier.Verify(tt.req()); err != tt.want {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

// A request with a bad signature must not use up the signer's nonce.
func TestBadSignatureDoesNotBurnTheNonce(t *testing.T) {
	f := newFixture(t)
	r := signed(t, http.MethodPost, "/v1/intents", `{}`, "agt_1", f.agentKey, t0)
	forged := httptest.NewRequest(http.MethodPost, "/v1/intents", strings.NewReader(`{"evil":true}`))
	forged.Header = r.Header.Clone()
	if _, _, err := f.verifier.Verify(forged); err != ErrBadSignature {
		t.Fatalf("forged: %v", err)
	}
	if _, _, err := f.verifier.Verify(r); err != nil {
		t.Fatalf("the genuine request must still pass: %v", err)
	}
}

func TestRequireMiddleware(t *testing.T) {
	f := newFixture(t)
	var seen Principal
	var seenBody string
	h := f.verifier.Require(KindAgent, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen, _ = FromContext(r.Context())
		b, _ := io.ReadAll(r.Body)
		seenBody = string(b)
		w.WriteHeader(http.StatusNoContent)
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, signed(t, http.MethodPost, "/v1/intents", `{"a":1}`, "agt_1", f.agentKey, t0))
	if rec.Code != http.StatusNoContent || seen.ID != "agt_1" || seenBody != `{"a":1}` {
		t.Fatalf("agent request: %d %+v %q", rec.Code, seen, seenBody)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signed(t, http.MethodPost, "/v1/intents", `{}`, "usr_1", f.userKey, t0))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"wrong_principal"`) {
		t.Fatalf("user key on an agent route: %d %s", rec.Code, rec.Body)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/intents", nil))
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), `"missing_signature"`) {
		t.Fatalf("unsigned: %d %s", rec.Code, rec.Body)
	}
}

func TestMemoryNoncesExpireAndSweep(t *testing.T) {
	now := t0
	m := &MemoryNonces{Now: func() time.Time { return now }}
	ctx := context.Background()

	if fresh, _ := m.Remember(ctx, "agt_1", "n", time.Minute); !fresh {
		t.Fatal("first use should be fresh")
	}
	if fresh, _ := m.Remember(ctx, "agt_2", "n", time.Minute); !fresh {
		t.Fatal("nonces are per signer")
	}
	if fresh, _ := m.Remember(ctx, "agt_1", "n", time.Minute); fresh {
		t.Fatal("second use within ttl must be refused")
	}
	now = now.Add(time.Minute)
	if fresh, _ := m.Remember(ctx, "agt_1", "n", time.Minute); !fresh {
		t.Fatal("after ttl the nonce may be stored again")
	}

	now = now.Add(time.Hour)
	for i := range 1024 {
		_, _ = m.Remember(ctx, "agt_x", strconv.Itoa(i), time.Second)
	}
	if m.Len() > 1024 {
		t.Fatalf("expired nonces were not swept: %d held", m.Len())
	}
}

// The worked example in docs/request-signing.md must match the code exactly.
func TestSpecExampleMatchesCode(t *testing.T) {
	doc, err := os.ReadFile("../../../docs/request-signing.md")
	if err != nil {
		t.Fatal(err)
	}
	want := string(StringToSign("POST", "/v1/intents", "agt_01", 1764756000, "n0nce-1234567890ab", []byte(`{"amount_paise":45000}`)))
	if !strings.Contains(string(doc), "```\n"+want+"\n```") {
		t.Fatalf("the spec's example is out of date; it should read:\n%s", want)
	}
}

// The same vector is pinned in mcp-server/test/signing.test.ts, so the Go
// verifier and the TypeScript signer can't drift apart.
func TestSigningVectorMatchesTheMCPServer(t *testing.T) {
	seed := make([]byte, 32)
	for i := range seed {
		seed[i] = byte(i)
	}
	key := ed25519.NewKeyFromSeed(seed)
	if got := base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey)); got != "A6EHv/POEL4dcN0Y50vAmWfk1jCbpQ1fHdyGZBJVMbg=" {
		t.Fatalf("public key %s", got)
	}
	msg := StringToSign("POST", "/v1/intents", "agt_01", 1764756000, "n0nce-1234567890ab", []byte(`{"amount_paise":45000}`))
	const want = "cAp7TVMhnfnEKc7YB4LXtRkGVEuKP9etr77E/olQsDR5FtIRUGMCuwz5iNYpTpCjweryklXRYA6v0vG9EOZ4AA=="
	if got := base64.StdEncoding.EncodeToString(ed25519.Sign(key, msg)); got != want {
		t.Fatalf("signature %s, want %s", got, want)
	}
}
