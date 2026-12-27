# Piegen launch review

## Release decision

Treat Piegen as a simulated UPI sandbox. The reviewed workspace includes an unpublished second payment adapter. Keep it out of the hosted demo. A live banking launch remains out of scope for these rails.

The review covered the project inventory, public repository and open issue list, local changes, dashboard, gateway, demo lifecycle, payment and approval contracts, simulator, agent and MCP package boundaries, dependency checks, deployment and CI. It used selected code paths and local tests. It did not probe the public service. The first database integration run was interrupted after discovering automatic local provider-key discovery. Razorpay test-mode activity during that run cannot be ruled out. The replacement run explicitly disabled provider calls. No review can establish that every defect has been found.

## Pros and cons

| Area | Strength | Limitation |
| --- | --- | --- |
| Delegated spending | User-signed mandates, explicit policy decisions and budget holds | A category grants access to any matching registered payee. Signing and review screens must make that scope clear. |
| Payment lifecycle | Approvals, reconciliation, receipts and undo exist end to end | Refunds are conditional. A settlement after hold expiry can exceed a cap. Never promise unconditional recovery. |
| Evidence | Ledger verification and separate receipt tooling | A locally stored receipt key or ledger head alone does not establish an independent audit trail. |
| Demonstration | Three scripted scenarios exercise a normal purchase, a hidden instruction and human review | A scripted shopping agent and synthetic risk data cannot predict behavior across real models or merchants. |
| Hosting | Static dashboard, bounded demo quotas and disposable accounts | A shared simulated payer, cold starts and a nightly reset limit uptime and isolation. |
| Engineering | Go unit and integration suites, policy checks and CI | Browser tests depend on local Chrome and the provider's checkout UI. Hosted runtime configuration can drift from the checkout. |

## Fixes and verification targets

| Priority | Finding | Change and regression check |
| --- | --- | --- |
| Release blocker | A demo startup could drop public tables and flush Redis before validating basic settings | Require explicit acknowledgement of disposable stores, check required settings and test keys, and serialize reset attempts under a Postgres transaction. See TestDemoPreflight. |
| High | A browser signed a starter mandate supplied wholly by the server | Verify identity, version, amounts, scope and validity against the presented starter terms before signing. Unit tests cover changed scope and lifetime. |
| High | A liveness response could pass with no working API | Use /readyz for the gateway in the blueprint, test bounded dependency checks and generic failure responses. Confirm a complete purchase separately. |
| High | Local Compose services were exposed beyond the machine | Bind all published ports to 127.0.0.1. Retain the service network and existing port numbers. |
| Medium | Session restoration after the daily reset and old stream callbacks could show stale information | Save expiration, end the session at reset, clear in-memory rows, ignore aborted callbacks, and wait for IndexedDB commits. |
| Medium | Approval PINs could be requested without an in-app setup path | Add PIN setup and change, confirmation and error handling. Clear entered approval PINs after use and ignore out-of-order inbox results. |
| Medium | Account reads lacked consistent cache controls and client request limits | Default API responses to no-store, keep public key caching explicit, avoid redirects and cookies, restrict gateway origins, and cap non-stream requests. |
| Medium | Inconsistent JSON validation and non-atomic rate counter expiry | Require single JSON input for core mandate, payment, demo, PIN setup, approval and push subscription writes. Use a Redis transaction for counters and return unavailable if the limiter is offline. |
| Medium | Dashboard CI ran an audit without compiling the application | Add type checks, unit tests and both site builds. |
| UX | Examples competed with credential entry and payment lists were hard to scan | Separate the hosted demo and operator login, add an interactive receipt, signed-limit summary, actionable inbox, recent-event search and verdict filters. |

The provider integration suite now defaults to fixtures even when a local environment file exists. Only set `PIEGEN_TEST_RAZORPAY=on` with explicit `PIEGEN_TEST_RAZORPAY_KEY_ID` and `PIEGEN_TEST_RAZORPAY_KEY_SECRET` when deliberately exercising an authorized provider test account. The hosted sandbox refuses to start with a provider key configured.

The MCP dependency audit reported one low-severity advisory in Hono 4.13.23. The lockfile now resolves 4.13.28. The affected Lambda adapter is not the normal stdio transport. All three Node package audits returned zero advisories after the update.

## Local verification

- Both self-hosted and demo builds completed. Svelte reported no errors or warnings. The browser, MCP and agent unit suites passed 20, 15 and 5 tests respectively. The 10 Python tests passed with no model or data regeneration committed.
- The gateway, simulator and warmup Go suites passed locally. The optional mock checkout initially timed out under parallel load and passed when rerun with fewer workers.
- On a disposable Postgres instance, gateway end-to-end, store and outbox integration tests passed with external payments disabled. All eight SQL files, simultaneous outbox draining, migration rollback and reapplication passed.
- Chrome exercised the built frontend at phone and desktop widths, first against fixtures and then with the local Go gateway, simulator, Postgres and Valkey. The flow covered browser signing, all three shopping scenarios, a denied approval, PIN setup, reload, search, ledger verification and sign-out. The local ledger showed the ₹164 purchase paid, the ₹4,999 request denied and a repeat order held for review.
- Go 1.27.4 advisory checks flagged four standard library issues on the gateway. The workspace, module toolchain selections, CI jobs and container builders now select Go 1.27.5. The repeat govulncheck scans on the patched toolchain found no vulnerabilities in the gateway, simulator or warmup module. See the [Go advisory database](https://pkg.go.dev/vuln/GO-2026-7038).
- The packaged dashboard uses the gateway URL from render.yaml. Only deployment to the intended hosting environment can verify the actual CORS, proxy headers, domain, quotas and secrets. The browser tests used local endpoints.

## Release checklist

1. Review the entire working tree before publishing. Include the new router, test adapter and related files if keeping the existing local changes. Exclude local keys, environment files and unrelated research outputs. Check the current remote tip and preserve generated reports on reconciliation.
2. Follow [hosting](hosting.md). Verify both data stores are disposable and exclusive before setting PIEGEN_DEMO_RESET. Validate the proxy overwrites the configured client-IP header. Keep metrics private, the origin allowlist exact and the simulator admin feature disabled.
3. Use a stable receipt seed and persistent VAPID key if using push. Confirm that the built dashboard points at the intended HTTPS gateway. Check CSP and headers on the actual hosted HTML. Verify readiness, simulator availability and a signed sandbox from a clean browser.
4. Run all three checkouts, approve and deny separate holds, verify one receipt independently, refund once, test containment, sign out and test the next-day restart on a disposable staging instance. Check phone pairing on supported devices. Check a slow network and refresh during a decision. Monitor failed reconciliations and budget discrepancies.
5. Require passing CI including integration, SQL, race, dependency and secret checks before rollout. Archive the previous compatible images and static build. Practice rollback with disposable data first. A rollback cannot undo a reset or an external payment.

## Remaining risks and next ideas

- **First priority** — Add persistent health monitoring for the entire signed checkout and settlement path. Alert on pending holds, delayed webhooks and failed refunds. Track both completion time and the share of sessions reaching a decision.
- **Next** — Let users compare two proposed mandates against the same basket without signing, then show which rule changed each outcome. Include an explicit payee-only versus category-wide choice.
- **Next** — Add a receipt timeline showing original decision, user action, settlement, refund eligibility and the current budget together. Make it accessible as a redacted export for support.
- **Research** — Compare scripted and model-driven agent outcomes on versioned scenarios and publish false holds alongside blocked requests. Calibrate risk by merchant category and track drift before changing thresholds.
- **Before any real-money pilot** — Work with an authorized provider on an approved payment flow. Replace browser automation, establish durable provider idempotency and settlement reconciliation, independently anchor audit history, separate tenants and keys, rehearse disaster recovery, and obtain independent security and regulatory review. Validate late settlement after hold expiry and concurrent retries. The test adapter is not evidence of live payment readiness.

See also the [decision log](design-decisions.md), [OWASP REST guidance](https://cheatsheetseries.owasp.org/cheatsheets/REST_Security_Cheat_Sheet.html) and [Hono dependency advisory](https://github.com/advisories/GHSA-fchq-xxfc-3c5m).
