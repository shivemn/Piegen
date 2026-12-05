# 8. Undo and the kill switch: refunds from a plan written before the money moves

Date: 2026-12-05 · Status: accepted

## Context

An agent can be tricked or stolen, and some bad payments will get through every check. The user needs to take back a payment, or everything a compromised agent did, quickly and without trusting anything the agent says. UPI has no chargeback the payer can start, so the only inverse of a payment is a refund from the payee's side; on the simulator (and later Razorpay test mode) the gateway can ask for one.

## Decision

- **A plan before money moves.** Every payment that isn't denied gets a reversal plan in the same transaction as its decision. A registry maps each action to its inverse (`upi.pay` to `upi.refund`); an action not in the registry gets a plan of kind `none` and cannot be undone.
- **Undo** (`POST /v1/intents/{id}/undo`, the owner only) runs the plan: a full refund of the payment's rail transaction. When the refund settles, one transaction moves the payment to `reversed`, marks the plan done, appends a `reversed` ledger row and queues `piegen.intent.reversed`. The API waits up to 5 seconds and answers 200 (reversed) or 202 (still on its way).
- **The money goes back to the mandate.** A reversed payment no longer counts as spent, in Redis (`unspend` script) and in the budget rebuild, which already left reversed payments out.
- **Each attempt has its own reference** (`<intent>-u<n>`), which the rail dedupes on, so asking again after a timeout never refunds twice, and a failed refund can be followed by a new one. A failed refund is retried after 1 and 2 minutes; after the third failure, or at once for a refusal like "not settled", the plan is marked failed, `piegen.reversal.failed` is queued and the user gets a push alert. The user can press Undo again; nothing retries a flagged reversal by itself.
- **A window.** A payment can be undone for 7 days after its decision (`PIEGEN_UNDO_WINDOW`), recorded in the plan and fixed there.
- **The kill switch** (`POST /v1/agents/{id}/contain`): in one transaction, revoke the agent and cancel its pending approvals (`decided_via = contain`); then release their holds and reverse its settled, reversible payments newest first, and queue `piegen.agent.contained` with a summary. Payments still in flight are reversed by the reconciler once they settle. Revoked is permanent: unlike a suspended agent, a revoked one cannot be reinstated, because its key may be in someone else's hands.
- **The drill.** Weekly (`PIEGEN_DRILL_EVERY`), the gateway pays ₹1 to `drill@piegen` from the payer account and refunds it, for every inverse in the registry, and records the result in `drills` with a `piegen.drill.passed` or `.failed` event. Drill payments have no intent; their webhooks are ignored.

## Consequences

- A refund needs the payee's side to cooperate. On a real UPI rail, that means the merchant's PSP, which is why Razorpay test mode (task 52) is the next rail: it can actually issue refunds.
- Giving the money back to the mandate means an agent could in principle spend, be undone, and spend again. That is acceptable because only the user can undo; an agent cannot call these routes.
- Revocation is checked on every request (no key cache), so it takes effect at once, at the cost of one indexed lookup per request.
