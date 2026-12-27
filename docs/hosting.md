# Hosting Piegen

## Public simulation

[piegen.pages.dev](https://piegen.pages.dev/) uses Cloudflare Pages with a stateless Pages Function. No external gateway, database, paid container, account key or payment provider is needed.

Connect the Git repository to Pages, select `main`, use `dashboard` as the root directory, `npm run build` as the command and `build` as the output. Use Node 22.12+ or 24. The [Pages build environment](https://developers.cloudflare.com/pages/configuration/build-configuration/) sets `CF_PAGES=1`. This activates the sandbox build and ignores any previous gateway URL. The optional self-hosted sign-in starts with a blank address.

The build emits [an advanced-mode Worker](https://developers.cloudflare.com/pages/functions/advanced-mode/) and a route manifest. Only `/sandbox/*` invokes the Worker. The SPA, fonts and all static assets stay on Pages. Each checkout uses one Function request. See [Pages Functions pricing](https://developers.cloudflare.com/pages/functions/pricing/) for the shared free quota. If the Function is unavailable, the UI shows a failure and commits no payment.

- `GET /sandbox/health` returns the service name and protocol version.
- `POST /sandbox/checkout` evaluates three fixed grocery scenarios using the starter limits and a small set of browser-supplied simulated totals. It checks the amount, payee, budget, recent payments, rate and approval count. It never authorizes money or calls a shop. It needs no identifying credentials.
- IndexedDB stores one local session, including a non-exportable signing key, demo mandates, simulated holds, payment history, a salted demo PIN verifier and the ledger. Use fictional information only. Session access expires at 03:00 IST. Sign-out clears the record. Closed browsers clear expired records when the app next opens.
- Multiple tabs coordinate mutations with a Web Lock. Approvals expire after ten minutes. The starter mandate is fixed for scripted checkouts. Additional signed examples are saved for inspection. A sandbox is bounded to 100 orders and 50 mandates. Start a new demo to reset it.
- Browser state is editable by its owner. The browser receipt format is `piegen.sandbox.receipt.v1`. Its embedded public key allows a file consistency check only. These receipts cannot establish independent payment evidence. The simulation does not run the Go risk scorer, bank rail, webhook or shared ledger.

For a local Pages build in PowerShell, run these commands from `dashboard`.

```powershell
npm ci
$env:PIEGEN_PAGES = '1'
npm run build
npx wrangler pages dev build --ip 127.0.0.1 --port 8788
```

Use the [browser acceptance check](sandbox-check.md) before and after releasing. Roll back by selecting the previous compatible Pages deployment. A version from before the Cloudflare migration may call a different gateway.

## Separate Go stack

Use the root [README](../README.md) and `deploy/docker-compose.yml` for the full Go gateway, simulator, PostgreSQL and Valkey setup. Build the dashboard outside Pages without `CF_PAGES` or `PIEGEN_PAGES`. Configure `VITE_PIEGEN_GATEWAY_URL` for a trusted gateway. Set `VITE_PIEGEN_DEMO=on` only for a Go gateway running in dedicated demo mode.

For Go demo mode only, provision exclusive disposable Postgres and Redis databases and confirm their identities before setting `PIEGEN_DEMO_RESET=dedicated-stores`. The reset can drop the public schema and flush Redis at startup on a new demo day. Never use shared data. Keep a single replica and stop old instances before a reset. Keep provider settings separate. Use `/readyz` for gateway dependencies and `/healthz` for process liveness. No such reset runs on the Pages sandbox.
