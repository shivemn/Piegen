# 6. Plain SQL with database/sql, and a built-in migrator

Date: 2026-12-03 · Status: accepted (replaces the sqlc + goose CLI plan in the design)

## Context

The design planned sqlc for typed queries and the goose CLI for migrations. While building Phase A, two things stood out: the gateway has only a handful of queries, and the most important rules (append-only ledger, chain checks, immutable mandates, idempotency) belong in the database itself, where no code path can skip them.

## Decision

- Migrations are plain SQL files in goose's format (`-- +goose Up` / `-- +goose Down`), embedded in the gateway binary and applied by a small migrator in `internal/store` (advisory lock, one transaction per file, a `schema_migrations` table). The goose CLI can still run the same files.
- Queries are hand-written with `database/sql`; the pgx driver is registered in `main`.
- Database rules are tested in SQL (`gateway/db/tests`, run by `gateway/db/run_sql_tests.sh`) against a real Postgres, including a check that migrations go down and up again cleanly.

## Consequences

- One fewer code generator and CLI to install, and every query stays visible in the file that uses it.
- The ledger's hash is computed identically in Go and in SQL; a shared test vector keeps them in step.
- Without sqlc, a typo in a column name is caught by integration tests, not at compile time. The integration tests run in CI on every push.
- If the query count grows past a few dozen, sqlc can be added later without changing the schema.
