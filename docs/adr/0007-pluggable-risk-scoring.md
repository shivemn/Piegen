# 7. Risk scorers chosen by configuration; payee risk as a parallel second opinion

Date: 2026-12-04 · Status: accepted

## Context

The gateway scores each payment for how unlike itself the agent is behaving (the rules from task 23, the LightGBM model from tasks 25 and 26). A second question, whether the payee is a mule account, is better answered by a separate system with its own data, such as Detektive. Demos and tests also need to force the approval and deny paths without training data.

## Decision

- One interface, `risk.Scorer`, and the scorer is configuration: `PIEGEN_RISK_SCORER` = `model` (default), `rules`, `none` or `fixed:<0-100>`.
- Payee risk is a separate interface, `risk.PayeeScorer`, wrapped around any scorer by `risk.WithPayee` and switched on with `PIEGEN_PAYEE_RISK`. Its contract with external scorers is `proto/piegen/risk/v1/payee_risk.proto` (gRPC).
- The payee call runs in parallel with the agent score, with a 20 ms deadline. The result is the higher of the two scores. A missed deadline or an error makes payee risk unknown: payments above a set amount (default ₹2,000) then go to a human, smaller ones proceed on the agent score.
- `static:<file>`, a fixed table of VPA to risk, is the stub payee scorer. `detektive:<address>` is reserved and refuses to start until the gRPC client exists, rather than silently scoring nothing.

## Consequences

- Swapping a scorer needs no code change; the decision records which scorer and version decided (`model_version`, e.g. `gbdt-f123991b+payee-static`).
- A payee scorer outage costs at most 20 ms and some extra approvals for large payments; it can never block payments outright or allow one the agent score would stop.
- The gRPC client is not written yet: there is no Detektive server to test it against. When there is, it implements `PayeeScorer` and nothing else changes.
