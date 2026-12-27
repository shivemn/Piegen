# Security

Piegen moves money on someone's behalf, so a vulnerability here is a real one. If you find one, please report it privately through GitHub's **Report a vulnerability** button on this repository, not in a public issue. You'll get a reply within a few days.

The threat model, and the test behind each mitigation, are in [docs/design.md](docs/design.md#threat-model).

## Where the secrets are

| Secret | Who holds it | Never |
| --- | --- | --- |
| An agent's Ed25519 key | The MCP server's environment or key file (`PIEGEN_AGENT_KEY_FILE`) | Sent anywhere; the gateway stores only the public key |
| A user's Ed25519 key | The user's browser: a non-extractable WebCrypto key in IndexedDB | Exported as raw private key bytes or sent to the gateway |
| `PIEGEN_RECEIPT_KEY` | The gateway | Logged; receipts carry only its public key ID |
| `PIEGEN_WEBHOOK_SECRET` | The gateway and the rail | Logged; webhooks are checked with a constant-time HMAC compare |
| `PIEGEN_VAPID_PRIVATE_KEY` | The gateway | Logged |
| Database and Redis passwords | The gateway's connection URLs | Logged |
| Approval PINs | Postgres, as salted PBKDF2-SHA256 hashes, compared in constant time | Stored or logged in clear |
| One-time approval links | The push notification | Usable twice, or after the approval expires |

Scripts running on the dashboard origin can ask a non-extractable key to sign. Keep that origin dedicated to the dashboard, preserve its content security policy, and sign out before leaving a shared device.

Local and CI values are throwaway values, marked as such where they appear. `.env` files, `.piegen-demo/` key folders and load-test runs are git-ignored.

## Keeping them out of logs

Both services write every log line through a redactor ([`internal/logging`](gateway/internal/logging/logging.go)). It replaces three kinds of thing:

- the configured secrets, wherever they appear;
- any attribute whose key names a secret (`password`, `token`, `pin`, `signature`, ...);
- anything shaped like one: URL credentials, secret query parameters, bearer tokens, PEM private keys, and long opaque URL path segments, such as web-push endpoints, which are capability URLs.

Redaction is a safety net, not permission. On every push, CI starts the gateway and the simulator with fresh canary secrets ([`scripts/check_log_secrets.sh`](scripts/check_log_secrets.sh)). It sends them payments, bank failures, a refund drill, replayed and forged requests and a forged webhook. Then `piegen-logscan` searches both logs for the canaries and for secret-shaped strings. The build fails if it finds one. The script then plants a secret in a copy of the log and fails if the scan misses it.

## Dependencies

CI runs `govulncheck` over every Go module and `npm audit --audit-level=high` over the MCP server, the agent and the dashboard. Go modules are pinned by `go.sum`; Node packages by lockfiles, installed with `npm ci`.
