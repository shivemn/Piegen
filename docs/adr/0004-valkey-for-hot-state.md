# 4. Valkey (Redis-compatible) for budgets and hot state

Date: 2026-12-02 · Status: accepted

## Context

The budget check must be atomic: two agents paying against one mandate at the same instant must never both succeed past the cap. Idempotency keys, rate limits and replay nonces also need fast, expiring storage.

## Decision

Keep hot state in Valkey, the open-source (BSD) fork of Redis, and do every check-and-change in a single Lua script. Postgres stays the source of truth; Valkey can be rebuilt from it.

## Consequences

- One round trip per payment does idempotency, rate limit and budget hold together (target: under 1 ms).
- Lua scripts run atomically on the server, so no locks are needed in Go.
- Valkey speaks the Redis protocol, so the standard Go Redis client and hosted Redis free tiers both work.
- Valkey and Postgres can drift if the process dies mid-way; a reconciler repairs Valkey from Postgres every minute (task 20).
- Using Valkey rather than Redis keeps every dependency under an open-source licence, matching Piegen's MIT licence.
