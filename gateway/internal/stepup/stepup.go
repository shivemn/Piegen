// Package stepup checks the PIN a user must enter to approve a high-value
// payment, so a tap on a notification is never enough on its own (UPI's
// additional factor of authentication, ADR 5).
//
// PINs are 4 to 8 digits, stored as PBKDF2-SHA256 hashes with a random
// salt. Each hash records its iteration count, so the count can rise later
// without invalidating PINs already set. Five wrong PINs lock the user's
// PIN for 15 minutes, whichever approval they were for.
package stepup

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// DefaultIterations follows OWASP's guidance for PBKDF2-SHA256.
const DefaultIterations = 600_000

var (
	ErrFormat = errors.New("stepup: a PIN is 4 to 8 digits")
	ErrNotSet = errors.New("stepup: no PIN set")
)

// WrongError is a wrong PIN, with the tries left before the lock.
type WrongError struct{ Left int }

func (e *WrongError) Error() string { return fmt.Sprintf("stepup: wrong PIN, %d tries left", e.Left) }

// LockedError means too many wrong PINs; no PIN is checked until Until.
type LockedError struct{ Until time.Time }

func (e *LockedError) Error() string {
	return "stepup: PIN locked until " + e.Until.UTC().Format(time.RFC3339)
}

// Store keeps each user's PIN hash and failed tries.
type Store interface {
	// PIN returns the hash ("" if none) and when the PIN is locked until (zero if not).
	PIN(ctx context.Context, userID string) (hash string, lockedUntil time.Time, err error)
	// SetPIN stores a new hash and clears failures and any lock.
	SetPIN(ctx context.Context, userID, hash string) error
	// Failed counts a wrong PIN; at max it locks the PIN until lockUntil and
	// starts counting again. It returns the failures now on record (0 once locked).
	Failed(ctx context.Context, userID string, max int, lockUntil time.Time) (failures int, locked bool, err error)
	// Succeeded clears the failure count.
	Succeeded(ctx context.Context, userID string) error
}

// Service sets and verifies PINs.
type Service struct {
	Store       Store
	Iterations  int           // for new hashes (default DefaultIterations)
	MaxFailures int           // default 5
	LockFor     time.Duration // default 15 minutes
	Now         func() time.Time
}

// Set stores a user's PIN. Changing an existing PIN needs the current one.
func (s *Service) Set(ctx context.Context, userID, pin, current string) error {
	if !valid(pin) {
		return ErrFormat
	}
	hash, _, err := s.Store.PIN(ctx, userID)
	if err != nil {
		return err
	}
	if hash != "" {
		if err := s.Verify(ctx, userID, current); err != nil {
			return err
		}
	}
	h, err := Hash(pin, s.iterations())
	if err != nil {
		return err
	}
	return s.Store.SetPIN(ctx, userID, h)
}

// Verify checks a PIN. It returns nil, ErrNotSet, *WrongError or *LockedError.
func (s *Service) Verify(ctx context.Context, userID, pin string) error {
	hash, locked, err := s.Store.PIN(ctx, userID)
	if err != nil {
		return err
	}
	if hash == "" {
		return ErrNotSet
	}
	now := s.now()
	if locked.After(now) {
		return &LockedError{Until: locked}
	}
	if ok, err := Check(hash, pin); err != nil {
		return err
	} else if ok {
		return s.Store.Succeeded(ctx, userID)
	}
	max, lockFor := s.MaxFailures, s.LockFor
	if max <= 0 {
		max = 5
	}
	if lockFor <= 0 {
		lockFor = 15 * time.Minute
	}
	failures, nowLocked, err := s.Store.Failed(ctx, userID, max, now.Add(lockFor))
	if err != nil {
		return err
	}
	if nowLocked {
		return &LockedError{Until: now.Add(lockFor)}
	}
	return &WrongError{Left: max - failures}
}

func valid(pin string) bool {
	if len(pin) < 4 || len(pin) > 8 {
		return false
	}
	for _, c := range pin {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// Hash makes "pbkdf2-sha256$<iterations>$<salt>$<hash>" (base64url, no padding).
func Hash(pin string, iterations int) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := pbkdf2.Key(sha256.New, pin, salt, iterations, 32)
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", iterations, enc.EncodeToString(salt), enc.EncodeToString(key)), nil
}

// Check compares a PIN with a stored hash in constant time.
func Check(stored, pin string) (bool, error) {
	parts := strings.Split(stored, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return false, errors.New("stepup: unrecognised PIN hash")
	}
	iterations, err := strconv.Atoi(parts[1])
	enc := base64.RawURLEncoding
	salt, err2 := enc.DecodeString(parts[2])
	want, err3 := enc.DecodeString(parts[3])
	if err != nil || err2 != nil || err3 != nil || iterations < 1 {
		return false, errors.New("stepup: damaged PIN hash")
	}
	got, err := pbkdf2.Key(sha256.New, pin, salt, iterations, len(want))
	if err != nil {
		return false, err
	}
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

func (s *Service) iterations() int {
	if s.Iterations > 0 {
		return s.Iterations
	}
	return DefaultIterations
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}
