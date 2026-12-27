# 11. Razorpay's test mode as a second rail, chosen by payee

Date: 2026-12-07 · Status: accepted

## Context

Every payment so far went over the UPI simulator, which Piegen also wrote, so passing tests could mean the gateway and the simulator merely agree with each other. A second rail with an API Piegen doesn't control checks that the gateway's design (submit, settle or fail, refund, webhooks, the reconciler) holds for a real provider.

Razorpay is a merchant-side payment gateway. It doesn't let one account push money to another's UPI ID: a merchant creates an order and a customer pays it. In test mode the customer is one of Razorpay's test UPI IDs, and no money moves.

## Decision

- **The rail plays the merchant's side.** To pay a merchant, the gateway creates an order on the merchant's Razorpay account (receipt = the payment's id), then a server-to-server UPI Collect payment from the test payer, and captures it if Razorpay hasn't. Refunds go through Razorpay's refund API, with the refund attempt's id as the receipt.
- **Idempotency through receipts.** A retried submit looks up the order by receipt and returns its payment; a retried refund looks up the payment's refunds by receipt. Neither pays twice.
- **The payer is simulated.** `success@razorpay` pays; `failure@razorpay` with one of Razorpay's reserved amounts (₹1.04, ₹2.01, ₹2.04, ₹3.01, ₹3.02, ₹4.04) fails, so tests can make a payment fail on purpose.
- **The rail is chosen by payee.** A Router sends each payment to the rail that lists its payee (`PIEGEN_RAZORPAY_MERCHANTS`; the simulator takes the rest), and each status check or refund to the rail whose id it is (`pay_`, `rfnd_`). A mandate therefore picks its rail through its payees. Each ledger row records which rail moved the money.
- **Results by webhook or by polling.** The client polls for up to 10 seconds after a submit or refund; Razorpay's webhooks (`/v1/rail/razorpay/webhooks`, verified by HMAC) and the reconciler finish anything slower.
- **Test keys only.** The gateway refuses a key that doesn't start with `rzp_test_`.

## Consequences

- A parity suite runs the same five stories (settle, payer declines, unknown payee, undo, retried submit) on both rails and requires the same end state: payment states, ledger events and budget.
- Razorpay test mode differs from real UPI, and the README says how: the payer side is simulated; all merchants settle into one account, with the merchant named in the order's notes and its category from configuration; UPI Collect, which NPCI is retiring for live payments, still works in test mode (a live integration would use Intent or QR, where the payer approves in their app); refunds land at once rather than in days; late authorisations and failed refunds aren't simulated, so those paths are tested on the simulator.
- Razorpay signs webhooks without a timestamp, so a captured webhook can be replayed. That is harmless here because applying a result twice changes nothing.
- Razorpay has no idempotency key for orders, so two submits for the same payment at the same instant could each find no order, create one and pay it. The gateway submits a payment once, and the reconciler asks again only after 2 minutes without an answer (`PendingCheckAfter`), far longer than a submit takes, so this needs a call to hang for minutes and then complete. The reconciler's check would then find the first order; a second payment would show up in Razorpay's dashboard but not in Piegen's ledger. A lock per payment in Redis around the submit would close it.
