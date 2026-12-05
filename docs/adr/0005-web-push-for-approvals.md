# 5. Web push for approvals

Date: 2026-12-02 · Status: accepted (replaces an earlier plan to use a Telegram bot)

## Context

Large or risky payments wait for the user's approval. The hosted demo is fully public, so a visitor should be able to try approvals without creating an account on another service.

## Decision

Send approval requests as web push notifications from the dashboard, which is installable as a PWA. The gateway signs pushes with VAPID keys. Approving happens on the dashboard's approval page, which shows the reasons and sends back a one-time token. High-value payments also need a PIN.

## Consequences

- No third-party account or bot to set up; it works for any visitor who allows notifications.
- On iPhone, web push works only after the dashboard is added to the Home Screen, and Safari does not show action buttons on notifications. The in-app approval inbox is therefore always available as the fallback.
- Push delivery is best-effort; approvals expire (default 10 minutes) and release their budget hold, so a lost notification never locks money.
- A tap on a notification is never enough for a high-value payment: the PIN step stands in for UPI's additional factor of authentication.

## Update (2026-12-04, task 29)

- Web push is implemented with the standard library only (`gateway/internal/webpush`): VAPID (RFC 8292) and aes128gcm payload encryption (RFC 8291), tested byte for byte against the RFC's worked example.
- Until the dashboard exists, the gateway itself serves the approval page, the pairing page and the service worker (`gateway/internal/web`). A browser joins a user's account through a one-time pairing link, so a phone never needs the user's signing key.
- Each notification carries its own one-time token, valid until the approval expires. Opening the page does not use it up; deciding does, in the same transaction as the decision. A used or expired token is refused.
- The gateway only posts to known push services (FCM, Mozilla, Apple, Windows), since subscription endpoints come from browsers.

## Update (2026-12-05, task 30)

- Step-up: approving a payment above `PIEGEN_STEP_UP_ABOVE` (default ₹5,000) needs the user's PIN on every path, the inbox and notification links alike; a step-up notification has no Approve button, only Deny, so approving means opening the page. Whether an approval needs the PIN is fixed when the payment is parked. The threshold is a gateway setting rather than a mandate field, so mandates and their signatures stay unchanged.
- PINs are 4 to 8 digits, stored as PBKDF2-SHA256 (600,000 iterations, random salt; the count is in each hash so it can rise). Five wrong PINs lock the PIN for 15 minutes. The PIN is checked before a link's token is used, so a mistyped PIN never costs the link. Denying never needs the PIN.
- Approval fatigue: an agent may ask for approval at most `PIEGEN_APPROVALS_PER_HOUR` times (default 5) in any hour, counted in Redis whether or not the user answered. The next request is denied with `approval_fatigue`, the agent is suspended in the same transaction, and the user gets an alert instead of another request. Only the agent's user can reinstate it, which clears the count.
