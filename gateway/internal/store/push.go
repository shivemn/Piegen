package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	"github.com/shivemn/piegen/gateway/internal/push"
	"github.com/shivemn/piegen/gateway/internal/webpush"
)

// Push implements push.Store on Postgres.
type Push struct{ DB *sql.DB }

var _ push.Store = Push{}

func (s Push) CreatePairing(ctx context.Context, userID string, codeHash [32]byte, expires time.Time) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO push_pairings (code_hash, user_id, expires_at) VALUES ($1, $2, $3)`,
		codeHash[:], userID, expires)
	return err
}

// Subscribe uses up a pairing code and saves the browser for its user, in
// one transaction. A browser that subscribes again replaces its old keys.
func (s Push) Subscribe(ctx context.Context, codeHash [32]byte, sub webpush.Subscription, userAgent string, at time.Time) (string, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	var userID string
	err = tx.QueryRowContext(ctx, `UPDATE push_pairings SET used_at = $2
		WHERE code_hash = $1 AND used_at IS NULL AND expires_at > $2 RETURNING user_id`, codeHash[:], at).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", push.ErrBadCode
	}
	if err != nil {
		return "", err
	}
	raw := make([]byte, 12)
	rand.Read(raw)
	id := "psub_" + hex.EncodeToString(raw)
	if len(userAgent) > 200 {
		userAgent = userAgent[:200]
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO push_subscriptions (id, user_id, endpoint, p256dh, auth, user_agent)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (endpoint) DO UPDATE SET user_id = EXCLUDED.user_id, p256dh = EXCLUDED.p256dh,
			auth = EXCLUDED.auth, user_agent = EXCLUDED.user_agent
		RETURNING id`, id, userID, sub.Endpoint, sub.P256dh, sub.Auth, userAgent).Scan(&id)
	if err != nil {
		return "", err
	}
	return id, tx.Commit()
}

func (s Push) Subscriptions(ctx context.Context, userID string) ([]push.Stored, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, endpoint, p256dh, auth FROM push_subscriptions
		WHERE user_id = $1 ORDER BY created_at`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []push.Stored
	for rows.Next() {
		var p push.Stored
		if err := rows.Scan(&p.ID, &p.Endpoint, &p.P256dh, &p.Auth); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s Push) Sent(ctx context.Context, id string, at time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE push_subscriptions SET last_sent_at = $2 WHERE id = $1`, id, at)
	return err
}

func (s Push) Delete(ctx context.Context, id string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE id = $1`, id)
	return err
}
