# Hosting the public demo

The demo runs on free tiers:
- **Render:** the gateway and the UPI simulator, which also serves the demo shops, plus Render Key Value for the budgets.
- **Neon:** Postgres.
- **Cloudflare Pages:** the dashboard.

**Upgrade step before deployment** — Provision disposable Postgres and Redis databases exclusive to this demo. Verify their identities and set `PIEGEN_DEMO_RESET=dedicated-stores` in the gateway environment. This explicitly authorizes daily deletion of the entire public schema and Redis database, including first startup. Never point this mode at shared data. Keep one gateway replica and stop the old process before a reset. The database lock serializes reset attempts but cannot coordinate traffic to an older replica or make Redis and Postgres one transaction. Keep Razorpay test settings separate. The gateway checks Postgres and Redis at `/readyz`, while `/healthz` checks the process alone.

With `PIEGEN_DEMO=on`, the gateway adds the things a public demo needs:

- **Sandboxes.** `POST /v1/demo/sandboxes` takes a public key the visitor's browser made, and creates a user and a shopping agent for it. The browser then signs the starter mandate itself. The agent's key is derived from `PIEGEN_DEMO_SECRET` and never leaves the gateway.
- **The demo agent.** `POST /v1/demo/runs`, signed by a sandbox's user, runs a scripted agent as that sandbox's agent against the demo shops. It's a Go copy of `agent/src/scripted.ts`, and like that one it does whatever a page tells it. It goes through the gateway's own API with signed requests, so it gets the same checks as any agent.
- **Limits per IP.** Five sandboxes an hour, sixty agent runs an hour, and 600 API requests a minute. The IP comes from `PIEGEN_CLIENT_IP_HEADER`.
- **A nightly wipe.** At 03:00 IST the gateway exits, and Render restarts it. Each time it starts in a new demo day, it drops and recreates the database schema and flushes Redis before running its migrations. The ledger refuses `TRUNCATE` and `DELETE`, as it should, so the whole schema goes.

## Deploy

1. **Neon**: create a project in AWS Singapore. Copy the **direct** connection string, not the pooled one: the live feed uses `LISTEN/NOTIFY`, which a pooler drops.
2. **Render**: New → Blueprint → this repository. Render reads [`render.yaml`](../render.yaml) and asks for `PIEGEN_DATABASE_URL`; paste the Neon string. Render generates every other secret. If a service name was taken and Render gave it a different URL, update the URLs in the environment.
3. **Cloudflare Pages**: Create → Pages → connect this repository.
   - Root directory: `dashboard`
   - Build command: `npm run build`
   - Output directory: `build`
   - Variables: `NODE_VERSION=22`, `VITE_PIEGEN_DEMO=on`, `VITE_PIEGEN_GATEWAY_URL=https://piegen-gateway.onrender.com`

   If the project's URL isn't `https://piegen.pages.dev`, set `PIEGEN_DASHBOARD_ORIGINS` on the gateway to it.

Free Render services sleep after 15 minutes without traffic. The first visit after that waits about a minute while they wake, and the dashboard says so.
