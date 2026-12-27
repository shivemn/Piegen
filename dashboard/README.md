# dashboard

For the public Cloudflare deployment use [the Pages hosting guide](../docs/hosting.md). The gateway configuration below applies to the separate self-hosted build.

The Piegen dashboard: a static SvelteKit app (Svelte 5, TypeScript, Tailwind) that talks to the gateway from the browser.

## How sign-in works

There are no passwords or cookies. You sign in with your user ID and your key (the `private_seed` from `go run ./gateway/cmd/piegen-keygen`). The browser imports the key as a non-extractable WebCrypto Ed25519 key and keeps it in IndexedDB: it survives a reload, but no script can read it back out. Every request is signed with it exactly as the MCP server signs agents' requests ([spec](../docs/request-signing.md)); the tests pin the same signing vector as the gateway's. Signing out deletes the key from the browser.

The gateway lets the dashboard's origin call it (CORS): set `PIEGEN_DASHBOARD_ORIGINS` on the gateway to where the dashboard is served (the local dev and preview servers are allowed by default). The page's Content Security Policy only runs the app's own scripts.

## The live feed

The feed reads `GET /v1/stream`, the gateway's Server-Sent Events, over `fetch` rather than `EventSource`, so the connection is signed like every other request. The gateway takes events from its outbox table as each transaction commits (Postgres `LISTEN`/`NOTIFY`), sends each user only their own, and replays what a reconnecting browser missed after `Last-Event-ID`. A new page starts with the last 50 events (`?recent=50`). Each live decision shows how long the gateway took and how soon it reached the screen: a few milliseconds on one machine, against a target of 250.

## Run it

```sh
npm ci
npm run dev        # http://localhost:5173, against the gateway at http://localhost:8080
npm test           # signing, the API client, money formatting
npm run check      # types
npm run build      # the static site, in build/
```

`VITE_PIEGEN_GATEWAY_URL` sets the gateway address the sign-in form starts with.

To sign in to the local stack, run `go run ./gateway/cmd/piegen-demo` (see [the demo](../docs/demo/claude-desktop.md)): the user is `usr_demo` and the key is in `.piegen-demo/user.key`.

## Deploy to Cloudflare Pages

In the Cloudflare dashboard: Workers & Pages, Create, Pages, Connect to Git, and pick this repository. Then:

| Setting | Value |
| --- | --- |
| Root directory | `dashboard` |
| Build command | `npm run build` |
| Build output directory | `build` |
| Environment variable | `NODE_VERSION` = `22` (SvelteKit 3 needs Node 22.17 or newer) |
| Environment variable | `VITE_PIEGEN_GATEWAY_URL` = your gateway's address (optional) |

Every push to `main` then redeploys. `static/_headers` sets Cloudflare's response headers, and there is no `404.html`, so Pages serves the app for every path. Add the Pages address (for example `https://piegen.pages.dev`) to the gateway's `PIEGEN_DASHBOARD_ORIGINS`.

The hosted dashboard can sign in to a gateway on your own machine: Chrome asks once for permission to reach your local network.
