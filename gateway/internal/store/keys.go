// Package store talks to Postgres through database/sql, so it works with
// any driver; the gateway registers pgx's database/sql driver in main.
package store

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"errors"

	"github.com/shivemn/piegen/gateway/internal/auth"
)

// Keys looks up signers' public keys in Postgres.
type Keys struct{ DB *sql.DB }

// LookupKey implements auth.KeyStore.
func (k Keys) LookupKey(ctx context.Context, keyID string) (auth.Principal, error) {
	kind, ok := auth.KindOf(keyID)
	if !ok {
		return auth.Principal{}, auth.ErrUnknownKey
	}

	var p auth.Principal
	var pub []byte
	var err error
	switch kind {
	case auth.KindAgent:
		var status string
		err = k.DB.QueryRowContext(ctx,
			`SELECT user_id, public_key, status FROM agents WHERE id = $1`, keyID).Scan(&p.UserID, &pub, &status)
		p.Revoked = status == "revoked"
	case auth.KindUser:
		p.UserID = keyID
		err = k.DB.QueryRowContext(ctx, `SELECT public_key FROM users WHERE id = $1`, keyID).Scan(&pub)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return auth.Principal{}, auth.ErrUnknownKey
	}
	if err != nil {
		return auth.Principal{}, err
	}
	p.Kind, p.ID, p.PublicKey = kind, keyID, ed25519.PublicKey(pub)
	return p, nil
}
