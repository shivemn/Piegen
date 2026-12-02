// Package webhook signs and verifies the simulator's webhook calls.
//
// The signature header looks like:
//
//	Railsim-Signature: t=1764744000,v1=5257a869...
//
// where v1 is hex(HMAC-SHA256(secret, "<t>.<raw body>")). Signing the
// timestamp together with the body lets a receiver reject both edited bodies
// and old requests replayed later. The gateway uses Verify on every webhook.
package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Header is the HTTP header that carries the signature.
const Header = "Railsim-Signature"

// DefaultTolerance is how old a signed request may be before it is refused.
const DefaultTolerance = 5 * time.Minute

var (
	ErrMissing      = errors.New("webhook: signature header missing")
	ErrMalformed    = errors.New("webhook: signature header malformed")
	ErrTooOld       = errors.New("webhook: timestamp outside tolerance")
	ErrBadSignature = errors.New("webhook: signature does not match")
)

// Sign returns the header value for body, signed at time at.
func Sign(secret []byte, at time.Time, body []byte) string {
	ts := strconv.FormatInt(at.Unix(), 10)
	return "t=" + ts + ",v1=" + hex.EncodeToString(mac(secret, ts, body))
}

// Verify checks header against body. It accepts any v1 entry that matches,
// so a sender can rotate secrets by signing with both for a while.
func Verify(secret []byte, header string, body []byte, now time.Time, tolerance time.Duration) error {
	if header == "" {
		return ErrMissing
	}

	var ts string
	var sigs [][]byte
	for _, part := range strings.Split(header, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			return fmt.Errorf("%w: %q", ErrMalformed, part)
		}
		switch k {
		case "t":
			ts = v
		case "v1":
			b, err := hex.DecodeString(v)
			if err != nil {
				return fmt.Errorf("%w: bad hex", ErrMalformed)
			}
			sigs = append(sigs, b)
		}
	}
	if ts == "" || len(sigs) == 0 {
		return fmt.Errorf("%w: need t and v1", ErrMalformed)
	}

	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return fmt.Errorf("%w: bad timestamp", ErrMalformed)
	}
	if age := now.Sub(time.Unix(sec, 0)); age > tolerance || age < -tolerance {
		return ErrTooOld
	}

	want := mac(secret, ts, body)
	for _, s := range sigs {
		if hmac.Equal(s, want) { // constant time
			return nil
		}
	}
	return ErrBadSignature
}

func mac(secret []byte, ts string, body []byte) []byte {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(ts))
	m.Write([]byte{'.'})
	m.Write(body)
	return m.Sum(nil)
}
