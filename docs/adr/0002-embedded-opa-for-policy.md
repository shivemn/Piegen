# 2. OPA embedded as a library for policy

Date: 2026-12-02 · Status: accepted

## Context

Payment rules (allowed payees, caps, time windows, which actions need approval) will change more often than the code. They must be testable on their own, versioned, and cheap to evaluate on every payment.

## Decision

Write rules in Rego and evaluate them with Open Policy Agent, embedded as a Go library inside the gateway, not as a separate OPA server.

## Consequences

- No network hop: a compiled query evaluates in-process in microseconds (target: under 200 µs, measured in task 22).
- Rules live in `policy/`, are tested with `opa test` in CI, and every decision stores the policy version that produced it.
- Rego is a new language to learn, and its errors can be hard to read at first.
- The gateway binary grows by the size of the OPA library; acceptable.
- If rules ever need to be shared by many services, OPA can move to a sidecar without changing the Rego.
