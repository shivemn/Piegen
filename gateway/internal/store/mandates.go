package store

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/shivemn/piegen/gateway/internal/domain"
	"github.com/shivemn/piegen/gateway/internal/mandates"
)

// Mandates implements mandates.Store on Postgres.
type Mandates struct{ DB *sql.DB }

var _ mandates.Store = Mandates{}

// sqlState reads the Postgres error code from any driver error that exposes
// it (pgx's *pgconn.PgError does), without importing the driver here.
func sqlState(err error) string {
	var se interface{ SQLState() string }
	if errors.As(err, &se) {
		return se.SQLState()
	}
	return ""
}

const uniqueViolation = "23505"

func (s Mandates) UserPublicKey(ctx context.Context, userID string) (ed25519.PublicKey, error) {
	var pub []byte
	err := s.DB.QueryRowContext(ctx, `SELECT public_key FROM users WHERE id = $1`, userID).Scan(&pub)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, mandates.ErrNotFound
	}
	return ed25519.PublicKey(pub), err
}

func (s Mandates) AgentOwner(ctx context.Context, agentID string) (string, error) {
	var user string
	err := s.DB.QueryRowContext(ctx, `SELECT user_id FROM agents WHERE id = $1`, agentID).Scan(&user)
	if errors.Is(err, sql.ErrNoRows) {
		return "", mandates.ErrNotFound
	}
	return user, err
}

const mandateColumns = `id, version, user_id, agent_id, purpose, total_cap_paise, per_txn_cap_paise,
	approval_threshold_paise, array_to_json(allowed_payees)::text, array_to_json(allowed_categories)::text,
	valid_from, valid_until, signature, status`

func (s Mandates) Latest(ctx context.Context, id string) (domain.Mandate, error) {
	row := s.DB.QueryRowContext(ctx, `SELECT `+mandateColumns+` FROM mandates WHERE id = $1 ORDER BY version DESC LIMIT 1`, id)
	return scanMandate(row)
}

// Version returns one exact version, whatever its status.
func (s Mandates) Version(ctx context.Context, id string, version int) (domain.Mandate, error) {
	row := s.DB.QueryRowContext(ctx, `SELECT `+mandateColumns+` FROM mandates WHERE id = $1 AND version = $2`, id, version)
	return scanMandate(row)
}

// ForAgent returns the latest version of each of the agent's mandates,
// whatever its status; callers filter with Usable.
func (s Mandates) ForAgent(ctx context.Context, agentID string) ([]domain.Mandate, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT ON (id) `+mandateColumns+` FROM mandates
		WHERE agent_id = $1 ORDER BY id, version DESC`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Mandate
	for rows.Next() {
		m, err := scanMandate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ForUser returns the latest version of each of the user's mandates, newest first.
func (s Mandates) ForUser(ctx context.Context, userID string) ([]domain.Mandate, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT * FROM (SELECT DISTINCT ON (id) `+mandateColumns+` FROM mandates
		WHERE user_id = $1 ORDER BY id, version DESC) m ORDER BY valid_from DESC, id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Mandate
	for rows.Next() {
		m, err := scanMandate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func scanMandate(row interface{ Scan(...any) error }) (domain.Mandate, error) {
	var m domain.Mandate
	var payees, cats, status string
	var total, perTxn, approval int64
	err := row.Scan(&m.ID, &m.Version, &m.UserID, &m.AgentID, &m.Purpose, &total, &perTxn, &approval,
		&payees, &cats, &m.ValidFrom, &m.ValidUntil, &m.Signature, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Mandate{}, mandates.ErrNotFound
	}
	if err != nil {
		return domain.Mandate{}, err
	}
	m.TotalCap, m.PerTxnCap, m.ApprovalThreshold = domain.Money(total), domain.Money(perTxn), domain.Money(approval)
	m.Status = domain.MandateStatus(status)
	if err := json.Unmarshal([]byte(payees), &m.AllowedPayees); err != nil {
		return domain.Mandate{}, fmt.Errorf("allowed_payees: %w", err)
	}
	if err := json.Unmarshal([]byte(cats), &m.AllowedCategories); err != nil {
		return domain.Mandate{}, fmt.Errorf("allowed_categories: %w", err)
	}
	return m, nil
}

func insertMandate(ctx context.Context, q DBTX, m domain.Mandate) error {
	payees, _ := json.Marshal(nonNil(m.AllowedPayees))
	cats, _ := json.Marshal(nonNil(m.AllowedCategories))
	_, err := q.ExecContext(ctx, `INSERT INTO mandates (id, version, user_id, agent_id, purpose, total_cap_paise,
			per_txn_cap_paise, approval_threshold_paise, allowed_payees, allowed_categories,
			valid_from, valid_until, signature, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8,
			ARRAY(SELECT jsonb_array_elements_text($9::jsonb)),
			ARRAY(SELECT jsonb_array_elements_text($10::jsonb)),
			$11, $12, $13, $14)`,
		m.ID, m.Version, m.UserID, m.AgentID, m.Purpose, int64(m.TotalCap), int64(m.PerTxnCap),
		int64(m.ApprovalThreshold), string(payees), string(cats), m.ValidFrom, m.ValidUntil, m.Signature, string(m.Status))
	if sqlState(err) == uniqueViolation {
		return mandates.ErrVersion
	}
	return err
}

func (s Mandates) Create(ctx context.Context, m domain.Mandate) error {
	return insertMandate(ctx, s.DB, m)
}

// Supersede locks the mandate's rows so two concurrent new versions cannot
// both pass the "is the latest v(n-1)?" check.
func (s Mandates) Supersede(ctx context.Context, next domain.Mandate) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit

	var latest int
	err = tx.QueryRowContext(ctx,
		`SELECT version FROM mandates WHERE id = $1 ORDER BY version DESC LIMIT 1 FOR UPDATE`, next.ID).Scan(&latest)
	if errors.Is(err, sql.ErrNoRows) {
		return mandates.ErrNotFound
	}
	if err != nil {
		return err
	}
	if latest != next.Version-1 {
		return mandates.ErrVersion
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE mandates SET status = 'superseded' WHERE id = $1 AND version = $2 AND status = 'active'`,
		next.ID, latest); err != nil {
		return err
	}
	if err := insertMandate(ctx, tx, next); err != nil {
		return err
	}
	return tx.Commit()
}

func (s Mandates) SetStatus(ctx context.Context, id string, version int, from, to domain.MandateStatus) (bool, error) {
	res, err := s.DB.ExecContext(ctx,
		`UPDATE mandates SET status = $4 WHERE id = $1 AND version = $2 AND status = $3`,
		id, version, string(from), string(to))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
