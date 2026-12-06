// Package auth verifies signed requests from agents and users.
// The wire format is specified in docs/request-signing.md.
package auth

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Header names and protocol constants.
const (
	HeaderKeyID     = "Piegen-Key-Id"
	HeaderTimestamp = "Piegen-Timestamp"
	HeaderNonce     = "Piegen-Nonce"
	HeaderSignature = "Piegen-Signature"

	Scheme      = "PIEGEN-ED25519-V1"
	MaxBody     = 64 << 10
	DefaultSkew = 5 * time.Minute
)

// SignatureHeaders are the headers a signed request carries.
var SignatureHeaders = []string{HeaderKeyID, HeaderTimestamp, HeaderNonce, HeaderSignature}

// Kind says who signed a request.
type Kind string

const (
	KindAgent Kind = "agent"
	KindUser  Kind = "user"
)

// KindOf derives the principal kind from an ID prefix.
func KindOf(keyID string) (Kind, bool) {
	switch {
	case strings.HasPrefix(keyID, "agt_"):
		return KindAgent, true
	case strings.HasPrefix(keyID, "usr_"):
		return KindUser, true
	}
	return "", false
}

// Principal is a verified signer.
type Principal struct {
	Kind      Kind
	ID        string
	UserID    string // the owner: the user's own ID, or the agent's user
	PublicKey ed25519.PublicKey
	Revoked   bool // agents only
}

// KeyStore finds a signer's public key. It returns ErrUnknownKey when none exists.
type KeyStore interface {
	LookupKey(ctx context.Context, keyID string) (Principal, error)
}

// NonceStore remembers nonces. Remember reports fresh=false when the
// (keyID, nonce) pair was already seen within ttl.
type NonceStore interface {
	Remember(ctx context.Context, keyID, nonce string, ttl time.Duration) (fresh bool, err error)
}

// Error is a refusal with a stable code for the client.
type Error struct {
	Status int
	Code   string
	Msg    string
}

func (e *Error) Error() string { return e.Code + ": " + e.Msg }

var (
	ErrMissing      = &Error{http.StatusUnauthorized, "missing_signature", "Piegen-Key-Id, -Timestamp, -Nonce and -Signature are required and must be well formed"}
	ErrStale        = &Error{http.StatusUnauthorized, "stale_request", "timestamp is outside the allowed window"}
	ErrUnknownKey   = &Error{http.StatusUnauthorized, "unknown_key", "no such agent or user"}
	ErrRevoked      = &Error{http.StatusForbidden, "agent_revoked", "this agent has been revoked"}
	ErrBadSignature = &Error{http.StatusUnauthorized, "bad_signature", "signature does not match the request"}
	ErrReplay       = &Error{http.StatusUnauthorized, "replayed_request", "this nonce was already used"}
	ErrWrongKind    = &Error{http.StatusForbidden, "wrong_principal", "this route does not accept this kind of key"}
	ErrBodyTooLarge = &Error{http.StatusRequestEntityTooLarge, "body_too_large", "body is over 64 KiB"}
)

var noncePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)

// StringToSign builds the exact bytes covered by the signature.
func StringToSign(method, requestURI, keyID string, timestamp int64, nonce string, body []byte) []byte {
	sum := sha256.Sum256(body)
	return []byte(strings.Join([]string{
		Scheme,
		strings.ToUpper(method),
		requestURI,
		keyID,
		strconv.FormatInt(timestamp, 10),
		nonce,
		hex.EncodeToString(sum[:]),
	}, "\n"))
}

// SignRequest signs r in place for keyID. The body is read and restored.
// The gateway's tests and Go clients use it; the MCP server implements the
// same spec in TypeScript.
func SignRequest(r *http.Request, keyID string, key ed25519.PrivateKey, at time.Time, nonce string) error {
	var body []byte
	if r.Body != nil {
		var err error
		if body, err = io.ReadAll(r.Body); err != nil {
			return err
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
	}
	ts := at.Unix()
	sig := ed25519.Sign(key, StringToSign(r.Method, r.URL.RequestURI(), keyID, ts, nonce, body))
	r.Header.Set(HeaderKeyID, keyID)
	r.Header.Set(HeaderTimestamp, strconv.FormatInt(ts, 10))
	r.Header.Set(HeaderNonce, nonce)
	r.Header.Set(HeaderSignature, base64.StdEncoding.EncodeToString(sig))
	return nil
}

// Verifier checks signed requests.
type Verifier struct {
	Keys   KeyStore
	Nonces NonceStore
	Now    func() time.Time // defaults to time.Now
	Skew   time.Duration    // defaults to DefaultSkew
}

// Verify checks r and returns the signer and the body it read.
// The order of checks matches docs/request-signing.md.
func (v *Verifier) Verify(r *http.Request) (Principal, []byte, error) {
	now, skew := time.Now, v.Skew
	if v.Now != nil {
		now = v.Now
	}
	if skew <= 0 {
		skew = DefaultSkew
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, MaxBody+1))
	if err != nil {
		return Principal{}, nil, ErrMissing
	}
	if len(body) > MaxBody {
		return Principal{}, nil, ErrBodyTooLarge
	}

	keyID := r.Header.Get(HeaderKeyID)
	nonce := r.Header.Get(HeaderNonce)
	ts, tsErr := strconv.ParseInt(r.Header.Get(HeaderTimestamp), 10, 64)
	sig, sigErr := base64.StdEncoding.DecodeString(r.Header.Get(HeaderSignature))
	if _, ok := KindOf(keyID); !ok || tsErr != nil || sigErr != nil ||
		len(sig) != ed25519.SignatureSize || !noncePattern.MatchString(nonce) {
		return Principal{}, nil, ErrMissing
	}

	if d := now().Sub(time.Unix(ts, 0)); d > skew || d < -skew {
		return Principal{}, nil, ErrStale
	}

	p, err := v.Keys.LookupKey(r.Context(), keyID)
	if errors.Is(err, ErrUnknownKey) {
		return Principal{}, nil, ErrUnknownKey
	}
	if err != nil {
		return Principal{}, nil, err
	}
	if p.Revoked {
		return Principal{}, nil, ErrRevoked
	}
	if len(p.PublicKey) != ed25519.PublicKeySize ||
		!ed25519.Verify(p.PublicKey, StringToSign(r.Method, r.URL.RequestURI(), keyID, ts, nonce, body), sig) {
		return Principal{}, nil, ErrBadSignature
	}

	// Only now, with a valid signature, is the nonce spent.
	fresh, err := v.Nonces.Remember(r.Context(), keyID, nonce, 2*skew)
	if err != nil {
		return Principal{}, nil, err
	}
	if !fresh {
		return Principal{}, nil, ErrReplay
	}
	return p, body, nil
}

type ctxKey struct{}

// FromContext returns the verified signer stored by Require.
func FromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(ctxKey{}).(Principal)
	return p, ok
}

// Require wraps next so it only runs for requests signed by the given kind.
// next sees the original body and can read the signer with FromContext.
func (v *Verifier) Require(kind Kind, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, body, err := v.Verify(r)
		if err != nil {
			var ae *Error
			if !errors.As(err, &ae) {
				ae = &Error{http.StatusServiceUnavailable, "auth_unavailable", "could not check the signature right now"}
			}
			WriteError(w, ae)
			return
		}
		if p.Kind != kind {
			WriteError(w, ErrWrongKind)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, p)))
	})
}

// WriteError writes the standard JSON error body.
func WriteError(w http.ResponseWriter, e *Error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(e.Status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": e.Code, "message": e.Msg})
}
