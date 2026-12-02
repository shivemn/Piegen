// Package db holds the SQL migrations and database tests.
// The migrations are embedded so the gateway binary can apply them itself.
package db

import "embed"

// Migrations are the goose-format files in migrations/, applied in order.
//
//go:embed migrations/*.sql
var Migrations embed.FS
