package webpush

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func unhex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

// The worked example of RFC 8291, Appendix A ("When I grow up, I want to be
// a watermelon"), as the web-push-libs reference tests carry it.
var (
	rfcPlaintext = []byte("When I grow up, I want to be a watermelon")
	rfcASPrivate = unhex("c9f58f89813e9f8e872e71f42aa64e1757c9254dcc62b72ddc010bb4043ea11c")
	rfcUAPublic  = unhex("042571b2becdfde360551aaf1ed0f4cd366c11cebe555f89bcb7b186a53339173168ece2ebe018597bd30479b86e3c8f8eced577ca59187e9246990db682008b0e")
	rfcUAPrivate = unhex("ab5757a70dd4a53e553a6bbf71ffefea2874ec07a6b379e3c48f895a02dc33de")
	rfcAuth      = unhex("05305932a1c7eabe13b6cec9fda48882")
	rfcSalt      = unhex("0c6bfaadad67958803092d454676f397")
	rfcBody      = unhex("0c6bfaadad67958803092d454676f397000010004104fe33f4ab0dea71914db55823f73b54948f41306d920732dbb9a59a53286482200e597a7b7bc260ba1c227998580992e93973002f3012a28ae8f06bbb78e5ec0ff297de5b429bba7153d3a4ae0caa091fd425f3b4b5414add8ab37a19c1bbb05cf5cb5b2a2e0562d558635641ec52812c6c8ff42e95ccb86be7cd")
)

func TestRFC8291Example(t *testing.T) {
	as, err := ecdh.P256().NewPrivateKey(rfcASPrivate)
	if err != nil {
		t.Fatal(err)
	}
	got, err := encrypt(Subscription{P256dh: rfcUAPublic, Auth: rfcAuth}, as, rfcSalt, rfcPlaintext)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, rfcBody) {
		t.Fatalf("body differs from the RFC:\n got %x\nwant %x", got, rfcBody)
	}
	if pt := decrypt(t, rfcUAPrivate, rfcAuth, got); !bytes.Equal(pt, rfcPlaintext) {
		t.Fatalf("decrypted %q", pt)
	}
}

// decrypt is what the browser does: the receiving side of RFC 8291.
func decrypt(t *testing.T, uaPriv, auth, body []byte) []byte {
	t.Helper()
	ua, err := ecdh.P256().NewPrivateKey(uaPriv)
	if err != nil {
		t.Fatal(err)
	}
	salt, rs, idlen := body[:16], binary.BigEndian.Uint32(body[16:20]), int(body[20])
	asPub, ct := body[21:21+idlen], body[21+idlen:]
	if rs != 4096 || idlen != 65 {
		t.Fatalf("header rs=%d idlen=%d", rs, idlen)
	}
	pub, err := ecdh.P256().NewPublicKey(asPub)
	if err != nil {
		t.Fatal(err)
	}
	shared, _ := ua.ECDH(pub)
	info := append(append([]byte("WebPush: info\x00"), ua.PublicKey().Bytes()...), asPub...)
	ikm, _ := hkdf.Key(sha256.New, shared, auth, string(info), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	pt, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	if pt[len(pt)-1] != 0x02 {
		t.Fatalf("last record not marked: %x", pt[len(pt)-1])
	}
	return pt[:len(pt)-1]
}

// browser makes a subscriber key pair, as PushManager.subscribe() would.
func browser(t *testing.T, endpoint string) (Subscription, []byte) {
	t.Helper()
	k, _ := ecdh.P256().GenerateKey(rand.Reader)
	return Subscription{Endpoint: endpoint, P256dh: k.PublicKey().Bytes(), Auth: bytes.Repeat([]byte{7}, 16)}, k.Bytes()
}

func TestEncryptIsFreshEachTime(t *testing.T) {
	sub, priv := browser(t, "https://fcm.googleapis.com/x")
	a, _ := Encrypt(sub, []byte("hello"))
	b, _ := Encrypt(sub, []byte("hello"))
	if bytes.Equal(a, b) {
		t.Fatal("same ciphertext twice: salt or key reused")
	}
	if got := decrypt(t, priv, sub.Auth, a); string(got) != "hello" {
		t.Fatalf("got %q", got)
	}
	if _, err := Encrypt(sub, make([]byte, 4000)); err == nil {
		t.Fatal("oversized payload accepted")
	}
}

func TestVAPIDHeader(t *testing.T) {
	v, scalar, err := GenerateVAPID()
	if err != nil {
		t.Fatal(err)
	}
	again, _ := NewVAPID(scalar)
	if !bytes.Equal(again.PublicKey(), v.PublicKey()) || len(v.PublicKey()) != 65 {
		t.Fatal("reloading the key changed it")
	}
	now := time.Unix(1796300000, 0)
	h, err := v.Authorization("https://fcm.googleapis.com/fcm/send/abc", "mailto:ops@example.com", now)
	if err != nil {
		t.Fatal(err)
	}
	tok, k, ok := strings.Cut(strings.TrimPrefix(h, "vapid t="), ", k=")
	if !ok || k != B64.EncodeToString(v.PublicKey()) {
		t.Fatalf("header %q", h)
	}
	parts := strings.Split(tok, ".")
	claimsJSON, _ := B64.DecodeString(parts[1])
	var claims struct {
		Aud string
		Exp int64
		Sub string
	}
	json.Unmarshal(claimsJSON, &claims)
	if claims.Aud != "https://fcm.googleapis.com" || claims.Exp != now.Add(12*time.Hour).Unix() || claims.Sub != "mailto:ops@example.com" {
		t.Fatalf("claims %+v", claims)
	}
	sig, _ := B64.DecodeString(parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if len(sig) != 64 || !ecdsa.Verify(&v.key.PublicKey, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Fatal("JWT signature does not verify")
	}
	if _, err := NewVAPID(make([]byte, 31)); err == nil {
		t.Fatal("short key accepted")
	}
}

func TestSend(t *testing.T) {
	var got *http.Request
	var body []byte
	status := http.StatusCreated
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, body = r, must(io.ReadAll(r.Body))
		w.WriteHeader(status)
	}))
	defer srv.Close()
	v, _, _ := GenerateVAPID()
	s := &Sender{VAPID: v, Subject: "mailto:ops@example.com", Hosts: []string{"127.0.0.1"}}
	sub, priv := browser(t, srv.URL+"/push/abc")

	if err := s.Send(context.Background(), sub, []byte(`{"title":"Approve?"}`), 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{"Content-Encoding": "aes128gcm", "TTL": "600", "Urgency": "high",
		"Content-Type": "application/octet-stream"} {
		if got.Header.Get(k) != want {
			t.Errorf("%s: %q", k, got.Header.Get(k))
		}
	}
	if !strings.HasPrefix(got.Header.Get("Authorization"), "vapid t=") {
		t.Errorf("Authorization %q", got.Header.Get("Authorization"))
	}
	if pt := decrypt(t, priv, sub.Auth, body); string(pt) != `{"title":"Approve?"}` {
		t.Fatalf("the browser would read %q", pt)
	}

	status = http.StatusGone
	if err := s.Send(context.Background(), sub, []byte("x"), time.Minute); !errors.Is(err, ErrGone) {
		t.Fatalf("410: %v", err)
	}
	status = http.StatusTooManyRequests
	if err := s.Send(context.Background(), sub, []byte("x"), time.Minute); err == nil || errors.Is(err, ErrGone) {
		t.Fatalf("429: %v", err)
	}
}

func TestOnlyKnownPushServices(t *testing.T) {
	s := &Sender{}
	for endpoint, ok := range map[string]bool{
		"https://fcm.googleapis.com/fcm/send/x":         true,
		"https://updates.push.services.mozilla.com/x":   true,
		"https://web.push.apple.com/x":                  true,
		"https://wns2-par02p.notify.windows.com/w/?x=1": true,
		"http://fcm.googleapis.com/x":                   false, // not TLS
		"https://evil.example.com/x":                    false,
		"https://fcm.googleapis.com.evil.com/x":         false,
		"https://169.254.169.254/latest/meta-data":      false, // the cloud metadata service
	} {
		if s.HostAllowed(endpoint) != ok {
			t.Errorf("%s: allowed %v", endpoint, !ok)
		}
	}
	if err := s.Send(context.Background(), Subscription{Endpoint: "https://evil.example.com/x"}, nil, time.Minute); err == nil {
		t.Fatal("sent to an unknown host")
	}
}

func TestValidate(t *testing.T) {
	sub, _ := browser(t, "https://fcm.googleapis.com/x")
	if err := sub.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]Subscription{
		"short auth": {Endpoint: sub.Endpoint, P256dh: sub.P256dh, Auth: []byte{1}},
		"bad key":    {Endpoint: sub.Endpoint, P256dh: make([]byte, 65), Auth: sub.Auth},
		"no url":     {Endpoint: "not a url", P256dh: sub.P256dh, Auth: sub.Auth},
	} {
		if bad.Validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
