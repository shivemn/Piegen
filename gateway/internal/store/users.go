package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/shivemn/piegen/gateway/internal/stepup"
)

// Users implements stepup.Store on Postgres.
type Users struct{ DB *sql.DB }

var _ stepup.Store = Users{}

// ErrUserNotFound means there is no user with that id.
var ErrUserNotFound = errors.New("user not found")

func (s Users) PIN(ctx context.Context, userID string) (string, time.Time, error) {
	var hash sql.NullString
	var locked sql.NullTime
	err := s.DB.QueryRowContext(ctx, `SELECT pin_hash, pin_locked_until FROM users WHERE id = $1`, userID).Scan(&hash, &locked)
	if errors.Is(err, sql.ErrNoRows) {
		return "", time.Time{}, fmt.Errorf("%w: %s", ErrUserNotFound, userID)
	}
	return hash.String, locked.Time, err
}

func (s Users) SetPIN(ctx context.Context, userID, hash string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE users SET pin_hash = $2, pin_failures = 0, pin_locked_until = NULL WHERE id = $1`,
		userID, hash)
	return err
}

// Failed counts a wrong PIN in one statement, so concurrent guesses can't
// slip past the limit.
func (s Users) Failed(ctx context.Context, userID string, max int, lockUntil time.Time) (int, bool, error) {
	var failures int
	var locked bool
	err := s.DB.QueryRowContext(ctx, `UPDATE users SET
			pin_failures     = CASE WHEN pin_failures + 1 >= $2 THEN 0 ELSE pin_failures + 1 END,
			pin_locked_until = CASE WHEN pin_failures + 1 >= $2 THEN $3 ELSE pin_locked_until END
		WHERE id = $1
		RETURNING pin_failures, pin_failures = 0 AND pin_locked_until = $3`, userID, max, lockUntil).Scan(&failures, &locked)
	return failures, locked, err
}

func (s Users) Succeeded(ctx context.Context, userID string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE users SET pin_failures = 0 WHERE id = $1 AND pin_failures <> 0`, userID)
	return err
}

// Name returns the user's display name. (A signed request has already
// shown the user exists.)
func (s Users) Name(ctx context.Context, userID string) (string, error) {
	var name string
	err := s.DB.QueryRowContext(ctx, `SELECT name FROM users WHERE id = $1`, userID).Scan(&name)
	return name, err
}
