# Architecture decision records

Short notes on choices that are hard to reverse, so the reasoning survives. A new decision gets the next number; a changed decision gets a new record that says which one it replaces.

| # | Decision | Status |
| --- | --- | --- |
| [1](0001-go-for-the-gateway.md) | Go for the gateway | accepted |
| [2](0002-embedded-opa-for-policy.md) | OPA embedded as a library for policy | accepted |
| [3](0003-nats-jetstream-for-events.md) | NATS JetStream for events, via a Postgres outbox | accepted |
| [4](0004-valkey-for-hot-state.md) | Valkey for budgets and hot state | accepted |
| [5](0005-web-push-for-approvals.md) | Web push for approvals | accepted |
| [6](0006-plain-sql-and-a-built-in-migrator.md) | Plain SQL with database/sql, and a built-in migrator | accepted |
| [7](0007-pluggable-risk-scoring.md) | Risk scorers chosen by configuration; payee risk as a parallel second opinion | accepted |
| [8](0008-undo-and-the-kill-switch.md) | Undo and the kill switch: refunds from a plan written before the money moves | accepted |
| [9](0009-verified-categories-and-recent-payments.md) | Verified merchant categories, and rules on recent payments | accepted |
| [10](0010-tracing-without-the-sdk.md) | Traces and metrics in OpenTelemetry's and Prometheus's formats, without their SDKs | accepted |
| [11](0011-razorpay-as-a-second-rail.md) | Razorpay's test mode as a second rail, chosen by payee | accepted |
