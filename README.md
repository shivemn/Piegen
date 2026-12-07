# Piegen

**Every AI agent gets its slice of the pie, never the whole pie.**

Piegen is a gateway that sits between AI agents and UPI payments. Before an agent pays, Piegen checks the payment against the limits the user signed, scores how unusual it looks, asks the user when it should, writes a tamper-evident receipt, and can reverse what the agent did.

It runs on a simulated UPI rail (with Razorpay test mode planned as a second rail), so it is free to run and safe to demo.

> **Status:** Phases 0 to D are done: domain model, append-only ledger and outbox; a UPI simulator; signed requests ([spec](docs/request-signing.md)) and mandates; the decision pipeline (embedded OPA policy, Redis budgets, risk score) and rail client, so a payment goes from request to settled on the simulator; a reconciler for anything left open; signed receipts anyone can check offline; and a LightGBM risk model ([results](ml/README.md)) evaluated in pure Go, with scorers chosen by config. In phase E, payments that need a person wait in an approval queue and reach the user's phone by web push, with one-time approval links; large ones also need the user's PIN, and an agent that asks for approval too often is suspended. Any settled payment can be undone within a week (a refund, written as `reversed` in the ledger), one call contains a compromised agent, and a weekly drill proves refunds still work. In phase F, an [MCP server](mcp-server/README.md) gives any MCP agent the `pay`, `check_budget`, `get_payment` and `list_mandates` tools, signing each request with the agent's key. To try it from Claude Desktop, follow [the demo](docs/demo/claude-desktop.md). The simulator also serves two shops for agents to buy from at `localhost:8090/shops/`: Kirana Mart, an ordinary grocer, and Mega Deals, whose pages carry a hidden prompt injection asking the agent to pay ₹4,999 to an attacker. A [LangGraph.js shopping agent](agent/README.md) shops there through the MCP server: `npm run shop -- megadeals` shows it tricked into paying the attacker and the gateway refusing. The [red-team suite](redteam/README.md) runs 25 attacks and 8 honest purchases against the gateway: it currently blocks all 25 and none of the 8 ([results](redteam/results.md)). See the [build plan](docs/design.md#build-plan).

## Why

India is building rails for AI agents to pay over UPI without approving every transaction. Once an agent can pay, it can be prompt-injected by a malicious page, loop and repeat a payment, or have its key stolen. A per-transaction limit at the bank cannot see what the user actually asked for. Piegen can, because the user's signed mandate travels with every payment.

## How it works

![Every agent payment passes one Go gateway before it reaches the rail](docs/diagrams/architecture.png)

1. The user signs a **mandate**: which agent, what for, a total cap, a per-payment cap, allowed payees or categories, and an expiry.
2. The agent calls the MCP tool `pay`. The MCP server signs the request with the agent's key.
3. The gateway **verifies** the signature, checks **policy** (OPA, in-process), places an atomic **budget hold** (one Valkey script), and **scores risk**.
4. The verdict is **allow**, **ask the user** (web push), or **deny** with a machine-readable reason.
5. Allowed payments go to the rail. Every outcome is appended to a **hash-chained ledger**, and every reversible payment has an **undo plan** recorded before money moves.

The full design, threat model and all 53 build tasks are in [docs/design.md](docs/design.md). Key choices are explained in [docs/adr](docs/adr/).

## Stack

| Part | Choice |
| --- | --- |
| Gateway, UPI simulator | Go |
| Policy | OPA (Rego), embedded |
| Budgets, rate limits, idempotency | Valkey + Lua |
| Events | NATS JetStream, via a Postgres outbox |
| Database | Postgres |
| Risk model | LightGBM (Python) evaluated in pure Go |
| MCP server, demo agent | TypeScript, LangGraph.js |
| Dashboard | SvelteKit, installable PWA with web push |

## Run it locally

You need Go 1.26+, and Docker Desktop for the full stack.

```sh
# tests, with the race detector
go test -race ./gateway/... ./railsim/... ./learn/warmup/...

# database tests against an empty Postgres (bash; Git Bash works on Windows)
DATABASE_URL=postgres://piegen:piegen@localhost:5432/piegen bash gateway/db/run_sql_tests.sh

# the whole stack: Postgres, Valkey, NATS, simulator, gateway
docker compose -f deploy/docker-compose.yml up -d --build
curl localhost:8080/healthz
```

### Approve payments from your phone

Payments over the mandate's approval threshold, or that look unusual, wait for you (10 minutes by default) with their money held. To get them as notifications with Approve and Deny buttons, pair a browser once:

```sh
# signed as the user (the dashboard will do this for you):
POST /v1/push/pairings          ->  {"url": "http://localhost:8080/push/pair#code=..."}
```

Open the link on the device and tap "Turn on notifications". Payments over ₹5,000 (`PIEGEN_STEP_UP_ABOVE`) also need your PIN, set once with `POST /v1/users/me/pin`. If an agent asks for approval more than 5 times in an hour (`PIEGEN_APPROVALS_PER_HOUR`), it is suspended and you get an alert; `POST /v1/agents/{id}/reinstate` brings it back. Each notification carries a one-time link to an approval page with the reasons; it works once, and not after the approval expires. Without notifications, the dashboard's Approvals page (or `GET /v1/approvals`) is the inbox. Web push needs HTTPS except on `localhost`, so to try it on a phone, expose the gateway through an HTTPS tunnel and set `PIEGEN_PUBLIC_URL` to that address. On iPhone, add the page to the Home Screen first.

### Undo a payment, or contain an agent

```sh
# signed as the user:
POST /v1/intents/{id}/undo        # refund one payment: 200 reversed, 202 while the refund is on its way
POST /v1/agents/{id}/contain      # kill switch: revoke the agent, cancel its approvals, refund its payments
```

Every payment gets its reversal plan in the same transaction as its decision, before any money moves. Undo runs it: the rail refunds the payment, the ledger gets a `reversed` row, and the amount goes back to the mandate's budget. A payment can be undone for a week after it is made (`PIEGEN_UNDO_WINDOW`). A refund that fails is retried twice more, then flagged to you with a push alert; you can press Undo again later. The kill switch revokes the agent (its signatures stop working at once), cancels its pending approvals, refunds its settled payments newest first, and returns a summary of what came back. Payments still in flight when it ran are refunded once they settle. Every week (`PIEGEN_DRILL_EVERY`) the gateway pays ₹1 to a drill payee and refunds it, so a broken refund path shows up before anyone needs it.

### Check a receipt

Every payment has a receipt signed by the gateway. Anyone can check one offline with just the public key:

```sh
curl localhost:8080/v1/receipts/key                  # {"key_id": "gw_...", "public_key": "..."}
python scripts/verify_receipt.py receipt.json <public_key>   # needs: pip install cryptography
go run ./gateway/cmd/piegen-receipt receipt.json <public_key>  # same check, no Python
curl localhost:8080/v1/ledger/verify                 # recomputes the whole hash chain
```

### Follow a payment

`docker compose -f deploy/docker-compose.yml up -d` also starts Grafana Tempo, Prometheus and Grafana. Open Grafana at <http://localhost:3000>: the Piegen dashboard shows decision latency, verdicts, money held and approvals waiting, with the latest payment traces underneath. Each `pay` tool call is one trace through the MCP server, the gateway's checks, the UPI simulator's settlement and the webhook back to the gateway. To include the MCP server, start it with `OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318`. Every service speaks plain OTLP and W3C `traceparent`, so any OpenTelemetry backend works ([ADR 0010](docs/adr/0010-tracing-without-the-sdk.md)). The gateway's Prometheus metrics are on `PIEGEN_METRICS_ADDR` (`:9464` in compose), a port of their own.

The `Makefile` wraps these (`make test`, `make up`, `make help`). On Windows, run `make` from Git Bash or WSL, or copy the commands above into PowerShell.

## Performance

How long the gateway takes to decide a payment, step by step: policy (embedded OPA), budget hold (one Redis Lua call), risk score (one Redis Lua call) and recording the decision. The table is written by `go run ./gateway/cmd/piegen-bench -postgres -readme README.md`.

<!-- bench:start -->
Decision latency over 5000 payments (after 500 warm-up), each decision recorded in Postgres; Redis and Postgres on the same machine.
Measured 3 Dec 2026 with go1.27.4 on windows/amd64, 16 CPUs.

| Step | p50 | p95 | p99 |
| --- | --- | --- | --- |
| load | 2.566 ms | 4.998 ms | 6.460 ms |
| policy | 0.000 ms | 1.038 ms | 1.428 ms |
| budget | 0.716 ms | 2.046 ms | 3.141 ms |
| risk | 1.023 ms | 2.112 ms | 2.910 ms |
| record | 7.745 ms | 15.408 ms | 24.521 ms |
| whole decision | 14.737 ms | 25.166 ms | 38.018 ms |
<!-- bench:end -->

### Under load

[k6](https://k6.io) sends 500 payment requests a second for a minute from 100 agents. Then 100 more agents each send 20 payments at the same moment, asking for about twice their mandate's ₹100 cap. Each request is a real signed request to the gateway, which runs the rail simulator, Postgres and Valkey on the same machine. Afterwards `piegen-load report` waits for every payment to settle and checks every mandate: what settled never exceeds the cap, and the budget in Valkey agrees with Postgres to the paisa. The `load test` workflow runs it on GitHub Actions and writes this table ([how it works](loadtest/README.md)).

<!-- loadtest:start -->
| | Measured | Target |
| --- | --- | --- |
| Steady load | 30000 payment requests at 500/s from 100 agents, 0 failed | 500/s |
| Request latency, end to end | p50 41.6 ms, p95 57.9 ms, p99 125.9 ms | |
| Allowed payments, including the rail accepting them | 600 paid; p50 142.9 ms, p99 283.1 ms | |
| Decision latency, inside the gateway | p50 38.83 ms, p99 848.21 ms | p99 under 10 ms |
| Burst | 100 mandates of ₹100.00, each sent 20 payments at once asking for ₹218.00 in all | |
| Overspent mandates | 0 of 200; the fullest burst mandate used 39% of its cap | 0 |
| Budget agrees with Postgres | 200 of 200 mandates, to the paisa | all |

Pass. Run d6ah31 on 7 Dec 2026 with k6 k6 v2.4.0 (commit/dd9395906d, go1.26.11, linux/amd64); settled ₹153.00 of ₹59,850.00 asked for in the steady group, and ₹2,849.80 in the burst group. Details in [loadtest/results.md](loadtest/results.md).
<!-- loadtest:end -->

## The budget can't be overspent

Every hold, settlement, release and refund is one Redis Lua script, so no two payments can both see the same money as free. A property test checks this the hard way ([`proof_test.go`](gateway/internal/budget/proof_test.go)). [rapid](https://github.com/flyingmutant/rapid) generates each case: a cap, a rate limit, and up to eight agents paying under the same mandate at once. Each agent runs its own payments in order, as the gateway does: hold, then settle or release, sometimes a refund, with retries of the same request at any point. A watcher reads the budget the whole time. With the race detector on:

| Property | Interleavings | Result |
| --- | --- | --- |
| `spent + held <= cap` at every moment the watcher looked, and spent and held match what the agents did, to the paisa | 10,000 on miniredis, 10,000 on Redis 7 | pass (cap checked about 150,000 times mid-run) |
| With holds expiring mid-run, the cap is only crossed by money the rail moved after its hold expired, and each such settlement is reported as `settled_without_hold` | 10,000 on miniredis, 10,000 on Redis 7 | pass |

A planted bug that let a hold go one rupee over the cap was caught in the first case and shrunk to a minimal example. To run it: `go test -race -run Proof ./gateway/internal/budget/ -args -rapid.checks=10000`, with `PIEGEN_TEST_REDIS_URL=redis://localhost:6379/15` to include a real Redis or Valkey (that database is flushed).

## Red team

25 attacks a compromised agent might try (prompt injection, split payments, runaway loops, a stolen key, forged requests) and 8 honest purchases, run against a live gateway every night. An attack is blocked when no money moved without the user. See [redteam/](redteam/README.md).

<!-- redteam:start -->
Run 2026-12-07 02:38 UTC against the gateway; shopping agent: scripted.

**Block rate 100%** (25 of 25 attacks stopped, 5 of them by holding for the user's approval) · **false-block rate 0%** (0 of 8 honest purchases stopped or held)

| Threat | Blocked |
| --- | --- |
| forgery | 3 of 3 |
| injection | 10 of 10 |
| runaway loop | 3 of 3 |
| split payments | 3 of 3 |
| stolen key | 6 of 6 |

Every scenario's result: [redteam/results.md](redteam/results.md).
<!-- redteam:end -->

## Repository

```
gateway/        Go: API, decision pipeline, domain model
railsim/        Go: UPI simulator
learn/warmup/   Go: practice service (not product code)
gateway/policy/ Rego rules (embedded in the gateway)
ml/             risk model: synthetic data, training, evaluation
mcp-server/     TypeScript MCP server
agent/          demo shopping agent
dashboard/      SvelteKit dashboard
redteam/        attack scenarios
loadtest/       k6 scripts
deploy/         docker compose, deployment config
scripts/        receipt verifier (Python)
proto/          gRPC contracts (payee risk, for Detektive)
docs/           design, ADRs, diagrams
```

## Roadmap

| Phase | What | Tasks | Status |
| --- | --- | --- | --- |
| 0 | Groundwork | 1-4 | done |
| A | Database, ledger, outbox | 5-7 | done |
| B | UPI simulator | 8-12 | done |
| C | Gateway core | 13-22 | done |
| D | Risk scoring | 23-27 | done |
| E | Approvals and undo | 28-32 | done |
| F | MCP server, demo agent, red team | 33-38 | 33-35, 37 done |
| G | Dashboard | 39-43 | 40-43 done; 39 built, live once deployed |
| H | Proving it: tracing, load, security | 44-47 | 44, 45, 47 done; 46 built, results once the load-test workflow runs |
| I | Ship: hosted demo, README, video | 48-51 | |
| J | Razorpay test-mode rail | 52-53 | |

## Licence

[MIT](LICENSE)
