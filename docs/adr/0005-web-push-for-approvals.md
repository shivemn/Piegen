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
