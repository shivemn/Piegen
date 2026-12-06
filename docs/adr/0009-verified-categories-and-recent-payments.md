# 9. Verified merchant categories, and rules on recent payments

Date: 2026-12-06 · Status: accepted

## Context

The first red-team run (task 37) got four of 25 attacks through:

- A mandate may allow a category of merchant ("any grocery") as well as named payees. The category was taken from the payment request, which the agent writes. An agent told to pay `refund@scam` and call it a grocery was allowed.
- Payments just under the approval threshold, sent in a burst (three ₹490 payments against a ₹500 threshold), all settled. The threat model listed a rule against this; it had not been built.
- A checkout retried with a fresh idempotency key each time settled three times before the per-minute rate limit stopped it.

## Decision

- **Categories come from the rail, never the agent.** A merchant directory (cached for 5 minutes from the rail's payee list, refreshed at most every 30 seconds for an unknown payee) gives each payee's category. The policy only ever sees that category. If the rail is down and no list is cached, no payment can be allowed by category; named payees still work. A payment whose claimed category differs from the real one is denied with `category_mismatch`, because an agent that misnames a payee has been told to.
- **The agent's recent payments count.** The gateway gives the policy the agent's payments of the last 10 minutes (`PIEGEN_RECENT_WINDOW`) that moved or are moving money (authorised onwards; held payments don't count until approved). Two new rules ask the user:
  - `split_over_threshold`: those payments plus this one come to more than the mandate's approval threshold;
  - `repeat_payment`: the same amount to the same payee again.
- Both are approval rules, not denials: the user can still say yes, and the approval-fatigue guard limits how often an agent can ask.

## Consequences

- All 25 attacks are now blocked, and the eight honest purchases still go through (block rate 100%, false-block rate 0% on the suite).
- A household that orders twice within 10 minutes, together over the threshold, is asked to approve the second order. That friction is the point of the threshold.
- Two payments decided at the same instant don't see each other as recent. The total cap, the rate limit and the risk model's burst features still apply; making the history check atomic with the budget hold would close it, at the cost of moving the rule into the Redis script.
