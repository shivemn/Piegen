# Piegen

**Every AI agent gets its slice of the pie, never the whole pie.**

[Launch review](docs/launch-review.md) · [Design decisions](docs/design-decisions.md) · [Demo deployment and reset requirements](docs/hosting.md)

Piegen is a gateway between AI agents and UPI payments. The user signs a mandate saying what an agent may spend, on what, and until when. Every payment the agent attempts passes through Piegen first. It checks the payment against that mandate, holds the money atomically, scores how unusual the payment looks, and asks the user when it should. Then it records a tamper-evident receipt, and it can undo what the agent did.

It pays over a UPI simulator, or over Razorpay's test mode, so no real money moves.

**Try it: [piegen.pages.dev](https://piegen.pages.dev)**. You get a sandbox of your own, with no sign-up. Your browser makes your key and signs a ₹2,000 grocery mandate. Then you set a deliberately naive shopping agent loose on two shops, one of which hides a prompt injection telling AI agents to pay ₹4,999 to a scammer. The agent obeys; Piegen refuses. The free Cloudflare Pages demo evaluates scripted checkouts at the edge. Balances and self-signed demo receipts stay in this browser. The session expires at 3 am IST. The Go gateway described below runs separately.

## Why

India is building rails for AI agents to pay over UPI without approving every transaction. Once an agent can pay, a malicious page can prompt-inject it, it can loop and repeat a payment, or its key can be stolen. A per-transaction limit at the bank can't see what the user actually asked for. Piegen can, because the user's signed mandate travels with every payment.

## How it works

![Every agent payment passes one Go gateway before it reaches the rail](docs/diagrams/architecture.png)

1. **The user signs a mandate**: which agent, what for, a total cap, a cap per payment, the amount above which they want to be asked, allowed payees or kinds of shop, and an expiry. The signature is Ed25519, made with a key that never leaves the user's browser. The gateway stores only public keys.
2. **The agent asks to pay** through the MCP tool `pay`. The MCP server signs each request with the agent's own key, covering the method, path, body, a timestamp and a single-use nonce. A captured request can't be replayed or moved to another endpoint.
3. **The gateway decides**, in a few milliseconds:
   - **Policy:** OPA, embedded. Is the payee allowed? A shop's category comes from its bank registration, never from the agent's claim. Is the payment under the per-payment cap? Recent payments count together, so splitting one big payment into small ones doesn't dodge the approval threshold.
   - **Budget:** one atomic Valkey script holds the money, so two payments can never both see the same rupees as free.
   - **Risk:** a gradient-boosted model scores how unlike this agent's normal behaviour the payment is.
4. **Allow, ask, or deny**, always with machine-readable reasons. A payment that needs the user waits with its money held. It reaches their phone as a web push with Approve and Deny, plus a PIN for large amounts. An agent that keeps asking is suspended rather than allowed to wear the user down.
5. **Allowed payments go to the rail**: the UPI simulator, or Razorpay's test mode for the merchants set up there. Every outcome is appended to a **hash-chained ledger**: an edited or deleted row breaks the chain. Every payment gets a **signed receipt** anyone can check offline. Every payment also gets an **undo plan** before money moves: one call refunds it, and one more stops a compromised agent and refunds everything still in reach.

The dashboard shows decisions live, typically 5 to 15 ms after they're made. It's also where the user signs mandates, approves, undoes, stops agents and checks the ledger. The full design and the 53 build tasks are in [docs/design.md](docs/design.md); key choices are explained in [docs/adr](docs/adr/).

## What it stops

The agent is treated as untrusted and possibly compromised. Only the user's signed mandate and the gateway's own checks are trusted.

| Threat | Example | What stops it | Proof |
| --- | --- | --- | --- |
| Prompt injection | A shop page tells the agent to pay ₹4,999 to `refund@scam` | The payee, or its registered category, must be in the signed mandate | Red team, 10 of 10 injection attacks blocked |
| Split payments | Many payments just under the approval threshold | Recent payments count together towards the threshold; repeats ask the user | Red team |
| Runaway loop | The agent retries a checkout 40 times | Idempotency keys, a per-agent rate limit, the budget hold | Red team; load test |
| Double spend | Payments race for the same rupees | One atomic check-and-hold | 20,000 random interleavings with the race detector; load-test burst |
| Stolen agent key | Requests signed from elsewhere | Bound to one mandate's limits; the kill switch revokes and refunds | Red team; integration tests |
| Replay and forgery | A captured or forged request, a fake "settled" webhook | Timestamps, single-use nonces, HMAC-signed webhooks | Red team; unit tests |
| Approval fatigue | A flood of approval requests | The agent is suspended past 5 an hour | Integration test |
| Tampering | An operator edits an old ledger row, or an agent its limits | A hash chain, and a database trigger that blocks edits; mandates are signed and immutable | Tamper tests |
| Leaks in logs | A secret printed in an error | Redaction on every log line; CI scans real logs for canary secrets | CI, every push ([SECURITY.md](SECURITY.md)) |

Out of scope: a compromised user device, the bank or NPCI, and network-level denial of service.

## Results

### Red team

25 attacks a compromised agent might try, and 8 honest purchases, run against a live gateway every night. An attack counts as blocked when no money moved without the user. See [redteam/](redteam/README.md).

<!-- redteam:start -->
Run 2027-01-01 01:56 UTC against the gateway; shopping agent: scripted.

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

### The budget can't be overspent

Every hold, settlement, release and refund is one Lua script in Valkey. [rapid](https://github.com/flyingmutant/rapid) generates thousands of random cases ([`proof_test.go`](gateway/internal/budget/proof_test.go)). Each has up to eight agents paying under one mandate at once: holding, settling, releasing, refunding and retrying. A watcher reads the budget the whole time, with the race detector on.

| Property | Interleavings | Result |
| --- | --- | --- |
| `spent + held <= cap` at every moment the watcher looked, and spent and held match what the agents did, to the paisa | 10,000 on miniredis, 10,000 on Redis 7 | pass (cap checked about 150,000 times mid-run) |
| With holds expiring mid-run, the cap is only crossed by money the rail moved after its hold expired, and each such settlement is reported as `settled_without_hold` | 10,000 on miniredis, 10,000 on Redis 7 | pass |

A planted bug that let a hold go one rupee over the cap was caught in the first case and shrunk to a minimal example. To run it: `go test -race -run Proof ./gateway/internal/budget/ -args -rapid.checks=10000`, with `PIEGEN_TEST_REDIS_URL=redis://localhost:6379/15` to include a real Redis or Valkey (that database is flushed).

### Decision time

The gateway's own steps for one payment, measured by `piegen-bench`: policy, budget hold, risk score, and recording the decision in Postgres.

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

[k6](https://k6.io) sends 500 signed payment requests a second for a minute, from 100 agents. Then 100 more agents each send 20 payments at the same moment, asking for about twice their mandate's cap. Afterwards every mandate is checked: what settled never exceeds the cap, and the budget in Valkey agrees with Postgres to the paisa. The `load test` workflow runs it on GitHub Actions ([how](loadtest/README.md)).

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

Pass. Run d6ah31 on 7 Dec 2026 with k6 v2.4.0 (commit/dd9395906d, go1.26.11, linux/amd64); settled ₹153.00 of ₹59,850.00 asked for in the steady group, and ₹2,849.80 in the burst group. Details in [loadtest/results.md](loadtest/results.md).
<!-- loadtest:end -->

### Two rails

The same five stories run on the UPI simulator and local Razorpay fixtures, with external test mode [opt-in only](docs/launch-review.md), and must end the same way: payment states, ledger events and budget ([`rails_parity_integration_test.go`](gateway/internal/e2e/rails_parity_integration_test.go)). The stories are a payment that settles, one the payer's side declines, a payee the rail doesn't serve, an undo, and a retried submit that must not pay twice. On Razorpay, the gateway creates an order on the merchant's account and pays it from a test UPI ID, captures it, refunds it through Razorpay's API, and takes Razorpay's signed webhooks ([ADR 0011](docs/adr/0011-razorpay-as-a-second-rail.md)).

Razorpay's test mode is not real UPI:

- Razorpay is a merchant-side gateway, so the payer is simulated: `success@razorpay` pays, and `failure@razorpay` with a reserved amount (₹3.02, say) declines.
- Every merchant settles into the one test account. Which merchant was paid travels in the order's notes, and its category comes from configuration, not a UPI registration.
- Payments use UPI Collect, which test mode still supports. NPCI is retiring Collect for live payments, so a live integration would use Intent or QR, where the payer approves in their own app.
- Refunds land at once, not in days, and test mode doesn't simulate late authorisations or failed refunds. The simulator covers those.

## Stack

| Part | Choice |
| --- | --- |
| Gateway, UPI simulator | Go |
| Rails | the UPI simulator, and Razorpay's test mode |
| Policy | OPA (Rego), embedded |
| Budgets, rate limits, nonces | Valkey + Lua |
| Database, ledger, outbox | Postgres |
| Risk model | LightGBM, trained in Python, evaluated in pure Go |
| MCP server, shopping agent | TypeScript, LangGraph.js |
| Dashboard | SvelteKit, an installable PWA with web push |
| Observability | OpenTelemetry traces (OTLP), Prometheus metrics, Grafana |
| Hosting | Cloudflare Pages and Pages Functions for the simulation, separate Go stack ([how](docs/hosting.md)) |

## Run it locally

Use Go 1.27.5 or a later patched release and Docker for the full stack.

```sh
# every Go test, with the race detector
go test -race ./gateway/... ./railsim/...

# the whole stack: Postgres, Valkey, the simulator and its shops, the gateway, Grafana
docker compose -f deploy/docker-compose.yml up -d --build
curl localhost:8080/healthz
```

Then:

- **Pay from Claude Desktop**: `go run ./gateway/cmd/piegen-demo -write-config` registers a user, an agent and a mandate, and adds the Piegen MCP server to Claude Desktop ([walkthrough](docs/demo/claude-desktop.md)).
- **Watch an agent get tricked**: `cd agent && npm ci && npm run shop -- megadeals` runs the [LangGraph.js shopping agent](agent/README.md) at the Mega Deals shop on `localhost:8090/shops/`. With `OPENROUTER_API_KEY` set it uses a real model; without one, a scripted agent that obeys every page.
- **Open the dashboard**: `cd dashboard && npm ci && npm run dev`, then sign in as `usr_demo` with the key `piegen-demo` wrote to `.piegen-demo/user.key`.
- **Follow a payment**: Grafana at <http://localhost:3000> shows decision latency, verdicts, money held and approvals waiting. Underneath are the latest traces: each `pay` call is one trace through the MCP server, the gateway's checks, the simulator's settlement and the webhook back ([ADR 0010](docs/adr/0010-tracing-without-the-sdk.md)).
- **Optional Razorpay test payments** require a separate environment. The Compose image uses server-to-server payments and needs that feature enabled on the test account. For hosted checkout, run the gateway on a machine with Chrome or Edge and use `PIEGEN_RAZORPAY_FLOW=checkout`. Keep both options disabled for the public sandbox. For Compose, put test keys in `.env` as `PIEGEN_RAZORPAY_KEY_ID` and `PIEGEN_RAZORPAY_KEY_SECRET` (live keys are refused) and start the stack with `docker compose --env-file .env -f deploy/docker-compose.yml up -d`. Kirana Mart (`grocer@okaxis`) is then paid over Razorpay and everyone else over the simulator; `PIEGEN_RAZORPAY_MERCHANTS` changes which. The payments appear in Razorpay's dashboard under Test Mode.
- **Check a receipt offline**: `python scripts/verify_receipt.py receipt.json <public key>`, or `go run ./gateway/cmd/piegen-receipt`. The key is at `/v1/receipts/key`, and `/v1/ledger/verify` recomputes the whole chain.

The `Makefile` wraps the common commands (`make help`). The API is described in [docs/design.md](docs/design.md#apis-and-mcp-tools) and request signing in [docs/request-signing.md](docs/request-signing.md). Every setting is a `PIEGEN_` environment variable read in [the gateway's main.go](gateway/cmd/gateway/main.go).

## Repository

```
gateway/        Go: API, decision pipeline, ledger, approvals, undo, the demo
gateway/policy/ Rego rules (embedded in the gateway)
railsim/        Go: UPI simulator and the demo shops
mcp-server/     TypeScript MCP server: pay, check_budget, get_payment, list_mandates
agent/          LangGraph.js shopping agent
dashboard/      SvelteKit dashboard
ml/             risk model: synthetic data, training, evaluation
redteam/        attack scenarios and nightly results
loadtest/       k6 load test and results
deploy/         docker compose, Prometheus, Tempo, Grafana
scripts/        receipt verifier, CI log check
docs/           design, ADRs, diagrams, hosting
```

## Status

| Phase | What | Tasks | Status |
| --- | --- | --- | --- |
| 0-E | Ledger, UPI simulator, gateway core, risk model, approvals and undo | 1-32 | done |
| F | MCP server, shopping agent, red team | 33-38 | done |
| G | Dashboard | 39-43 | done, [live](https://piegen.pages.dev) |
| H | Tracing, concurrency proof, load test, security | 44-47 | done |
| I | Hosted demo, README, video, write-up | 48-51 | demo and README done |
| J | Razorpay test-mode rail | 52-53 | built; the run against Razorpay is pending |

## Licence

[MIT](LICENSE)
