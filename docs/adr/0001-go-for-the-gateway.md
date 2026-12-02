# 1. Go for the gateway

Date: 2026-12-02 · Status: accepted

## Context

Every agent payment passes through the gateway, so its own work has to stay under 10 ms at p99. The hosted demo runs on free tiers with little memory, where the service may also be woken from sleep. I already use Java and Spring Boot at work and in the credit event pipeline.

## Decision

Write the gateway and the UPI simulator in Go, using the standard library's `net/http` where it is enough.

## Consequences

- One small static binary per service; it starts in milliseconds and idles in tens of MB.
- Garbage-collector pauses are short by default, which keeps p99 steady without tuning.
- OPA can run inside the same process (ADR 2), which is only possible in Go.
- Go's race detector becomes the main tool for proving the budget code is correct.
- Cost: I am new to Go, so the first tasks are slower. Task 1 (the warm-up) exists for this.
- Java's ML tooling is more mature than Go's; the risk model is trained in Python and evaluated by a small pure-Go tree evaluator instead (task 26).
