// Package webpush sends Web Push messages with only the standard library:
// VAPID authentication (RFC 8292) and payload encryption (RFC 8291, the
// aes128gcm content coding of RFC 8188).
//
// The push service (FCM for Chrome, Mozilla's for Firefox, Apple's for
// Safari) only relays bytes it cannot read: the payload is encrypted for
// the one browser that subscribed.
package webpush

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Subscription is what the browser's PushManager.subscribe() returns.
type Subscription struct {
	Endpoint string
	P256dh   []byte // the browser's public key, 65 bytes uncompressed P-256
	Auth     []byte // the browser's 16-byte auth secret
}

// Validate checks the shape of a subscription.
func (s Subscription) Validate() error {
	u, err := url.Parse(s.Endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return fmt.Errorf("webpush: endpoint %q is not a URL", s.Endpoint)
	}
	if len(s.Auth) != 16 {
		return fmt.Errorf("webpush: auth secret is %d bytes, want 16", len(s.Auth))
	}
	if _, err := ecdh.P256().NewPublicKey(s.P256dh); err != nil {
		return fmt.Errorf("webpush: p256dh is not a P-256 public key: %w", err)
	}
	return nil
}

// B64 is the unpadded base64url that browsers use for push keys.
var B64 = base64.RawURLEncoding

// ---- VAPID (RFC 8292) ----

// VAPID is the application server's key pair. Browsers subscribe with its
// public key, and every push is signed with the private key, so only this
// server can push to its subscribers.
type VAPID struct {
	key *ecdsa.PrivateKey
	pub []byte
}

// NewVAPID loads a 32-byte P-256 private scalar.
func NewVAPID(scalar []byte) (*VAPID, error) {
	k, err := ecdh.P256().NewPrivateKey(scalar)
	if err != nil {
		return nil, fmt.Errorf("webpush: VAPID key: %w", err)
	}
	pub := k.PublicKey().Bytes() // 0x04 || X || Y
	return &VAPID{pub: pub, key: &ecdsa.PrivateKey{
		PublicKey: ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(pub[1:33]), Y: new(big.Int).SetBytes(pub[33:])},
		D:         new(big.Int).SetBytes(scalar),
	}}, nil
}

// GenerateVAPID makes a new key pair and returns it with its private scalar.
func GenerateVAPID() (*VAPID, []byte, error) {
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	v, err := NewVAPID(k.Bytes())
	return v, k.Bytes(), err
}

// PublicKey is the key browsers pass as applicationServerKey (65 bytes).
func (v *VAPID) PublicKey() []byte { return v.pub }

// Authorization returns the header value for one push: a JWT for the push
// service's origin, valid for 12 hours, and the public key.
func (v *VAPID) Authorization(endpoint, subject string, now time.Time) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	header := B64.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`))
	claims, _ := json.Marshal(map[string]any{
		"aud": u.Scheme + "://" + u.Host, "exp": now.Add(12 * time.Hour).Unix(), "sub": subject,
	})
	signing := header + "." + B64.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signing))
	r, s, err := ecdsa.Sign(rand.Reader, v.key, digest[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64) // JWS ES256: r || s, 32 bytes each
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return "vapid t=" + signing + "." + B64.EncodeToString(sig) + ", k=" + B64.EncodeToString(v.pub), nil
}

// ---- Encryption (RFC 8291 + RFC 8188) ----

const recordSize = 4096

// Encrypt seals plaintext for one subscription, with a fresh key and salt.
func Encrypt(sub Subscription, plaintext []byte) ([]byte, error) {
	as, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	return encrypt(sub, as, salt, plaintext)
}

func encrypt(sub Subscription, as *ecdh.PrivateKey, salt, plaintext []byte) ([]byte, error) {
	if len(plaintext) > recordSize-16-1-86 {
		return nil, errors.New("webpush: payload too large for one record")
	}
	ua, err := ecdh.P256().NewPublicKey(sub.P256dh)
	if err != nil {
		return nil, fmt.Errorf("webpush: p256dh: %w", err)
	}
	shared, err := as.ECDH(ua)
	if err != nil {
		return nil, err
	}
	asPub := as.PublicKey().Bytes()

	// RFC 8291 section 3.4: mix the auth secret and both public keys in.
	keyInfo := append(append([]byte("WebPush: info\x00"), sub.P256dh...), asPub...)
	ikm, err := hkdf.Key(sha256.New, shared, sub.Auth, string(keyInfo), 32)
	if err != nil {
		return nil, err
	}
	// RFC 8188 section 2.2 and 2.3: content key and nonce from the salt.
	cek, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	// Header: salt, record size, key id length, key id (our public key).
	var out bytes.Buffer
	out.Write(salt)
	binary.Write(&out, binary.BigEndian, uint32(recordSize))
	out.WriteByte(byte(len(asPub)))
	out.Write(asPub)
	// One record: the plaintext, then 0x02 to mark it as the last.
	out.Write(gcm.Seal(nil, nonce, append(append([]byte{}, plaintext...), 0x02), nil))
	return out.Bytes(), nil
}

// ---- Sending (RFC 8030) ----

// ErrGone means the subscription no longer exists (the user unsubscribed or
// the browser dropped it): delete it.
var ErrGone = errors.New("webpush: subscription gone")

// DefaultHosts are the push services of current browsers. Endpoints come
// from browsers, so the gateway only ever posts to these hosts.
var DefaultHosts = []string{
	"fcm.googleapis.com", "updates.push.services.mozilla.com", ".push.apple.com", ".notify.windows.com",
}

// Sender delivers messages.
type Sender struct {
	VAPID   *VAPID
	Subject string // a mailto: or https: contact for the push service
	Hosts   []string
	HTTP    *http.Client
	Now     func() time.Time
}

// HostAllowed reports whether an endpoint is on a known push service. An
// entry starting with "." matches any subdomain.
func (s *Sender) HostAllowed(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil {
		return false
	}
	hosts := s.Hosts
	if hosts == nil {
		hosts = DefaultHosts
	}
	host := u.Hostname()
	for _, h := range hosts {
		if host == h || (strings.HasPrefix(h, ".") && strings.HasSuffix(host, h)) {
			return u.Scheme == "https" || host == "127.0.0.1" || host == "localhost"
		}
	}
	return false
}

// Send encrypts and posts one message. ttl is how long the push service
// keeps it for an offline browser.
func (s *Sender) Send(ctx context.Context, sub Subscription, payload []byte, ttl time.Duration) error {
	if !s.HostAllowed(sub.Endpoint) {
		return fmt.Errorf("webpush: %s is not a known push service", sub.Endpoint)
	}
	body, err := Encrypt(sub, payload)
	if err != nil {
		return err
	}
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	authz, err := s.VAPID.Authorization(sub.Endpoint, s.Subject, now)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.Endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", authz)
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", strconv.Itoa(int(ttl.Seconds())))
	req.Header.Set("Urgency", "high")
	hc := s.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("webpush: %w", err)
	}
	defer resp.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return ErrGone
	default:
		return fmt.Errorf("webpush: push service said %d: %s", resp.StatusCode, bytes.TrimSpace(msg))
	}
}
