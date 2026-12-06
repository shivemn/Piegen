package store

import (
	"context"
	"database/sql"

	"github.com/shivemn/piegen/gateway/internal/metrics"
)

// RegisterGauges adds gauges read from the database at scrape time: money
// held for payments in flight, approvals waiting, and payments by state.
func RegisterGauges(r *metrics.Registry, db *sql.DB) {
	r.NewGaugeFunc("piegen_held_paise", "Money held on mandates for payments waiting for approval or the rail.", nil,
		func(ctx context.Context) ([]metrics.Sample, error) {
			var paise float64
			err := db.QueryRowContext(ctx, `SELECT COALESCE(sum(amount_paise), 0) FROM payment_intents
				WHERE state IN ('pending_approval', 'authorised', 'submitted')`).Scan(&paise)
			return []metrics.Sample{{Value: paise}}, err
		})
	r.NewGaugeFunc("piegen_holds", "Payments holding money: waiting for approval or the rail.", nil,
		func(ctx context.Context) ([]metrics.Sample, error) {
			var n float64
			err := db.QueryRowContext(ctx, `SELECT count(*) FROM payment_intents
				WHERE state IN ('pending_approval', 'authorised', 'submitted')`).Scan(&n)
			return []metrics.Sample{{Value: n}}, err
		})
	r.NewGaugeFunc("piegen_approvals_pending", "Approvals waiting for a person.", nil,
		func(ctx context.Context) ([]metrics.Sample, error) {
			var n float64
			err := db.QueryRowContext(ctx, `SELECT count(*) FROM approvals WHERE status = 'pending' AND expires_at > now()`).Scan(&n)
			return []metrics.Sample{{Value: n}}, err
		})
	r.NewGaugeFunc("piegen_payments", "Payments by state.", []string{"state"},
		func(ctx context.Context) ([]metrics.Sample, error) {
			rows, err := db.QueryContext(ctx, `SELECT state, count(*) FROM payment_intents GROUP BY state`)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			var out []metrics.Sample
			for rows.Next() {
				var state string
				var n float64
				if err := rows.Scan(&state, &n); err != nil {
					return nil, err
				}
				out = append(out, metrics.Sample{Labels: []string{state}, Value: n})
			}
			return out, rows.Err()
		})
}
