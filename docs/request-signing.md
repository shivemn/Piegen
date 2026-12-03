# Request signing

Every request that acts for an agent or a user is signed with that principal's Ed25519 key. The gateway stores only public keys; private keys stay with the agent (the MCP server) or in the user's browser.

## Headers

| Header | Value |
| --- | --- |
| `Piegen-Key-Id` | The signer's ID: `agt_...` for an agent, `usr_...` for a user |
| `Piegen-Timestamp` | Unix time in seconds, as decimal digits |
| `Piegen-Nonce` | 16 to 64 characters from `A-Z a-z 0-9 _ -`, never reused by the same signer |
| `Piegen-Signature` | Base64 (standard, padded) of the 64-byte Ed25519 signature |

## What is signed

The signature covers this exact byte string, with `\n` (0x0A) between lines and no trailing newline:

```
PIEGEN-ED25519-V1
<METHOD>
<REQUEST-URI>
<KEY-ID>
<TIMESTAMP>
<NONCE>
<BODY-SHA256>
```

- `METHOD` is upper case: `POST`.
- `REQUEST-URI` is the path plus the raw query, exactly as sent: `/v1/intents?dry_run=1`.
- `BODY-SHA256` is the lowercase hex SHA-256 of the raw body bytes; for an empty body, the hash of zero bytes (`e3b0c442...b855`).

Example for `POST /v1/intents` with body `{"amount_paise":45000}`:

```
PIEGEN-ED25519-V1
POST
/v1/intents
agt_01
1764756000
n0nce-1234567890ab
822caf6d761342ec7ffb9b75d92dfb44fc82341475e1227db0fa225a914ba5cb
```

## What the gateway checks, in order

1. All four headers are present and well formed. Otherwise `401 missing_signature`.
2. The timestamp is within 5 minutes of the gateway's clock, either way. Otherwise `401 stale_request`.
3. The key ID belongs to a known agent or user. Otherwise `401 unknown_key`.
4. A revoked agent is refused: `403 agent_revoked`. A suspended agent still passes here, and the payment pipeline denies it with a reason.
5. The signature verifies against the stored public key. Otherwise `401 bad_signature`.
6. The nonce has not been seen from this signer within the last 10 minutes. Otherwise `401 replayed_request`. Nonces are only recorded after the signature verifies, so nobody can burn a signer's nonces.
7. The route accepts this kind of signer (agent routes refuse user keys and the other way round). Otherwise `403 wrong_principal`.

Bodies over 64 KiB are refused with `413 body_too_large` before any of this.

## Why this shape

- Signing the method, URI and body hash means a captured signature cannot be moved to another endpoint or another payload.
- The timestamp bounds how long a captured request is useful; the nonce makes it single-use inside that window.
- Line-separated fields with a version tag on the first line leave room for a `V2` without ambiguity.
