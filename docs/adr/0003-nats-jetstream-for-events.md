# 3. NATS JetStream for events

Date: 2026-12-02 · Status: accepted

## Context

State changes (decided, settled, reversed, contained) must reach the dashboard and later consumers without slowing the payment path. My last project used Kafka. Here the event volume is small, and the hosted demo has to run for free.

## Decision

Use NATS JetStream as the event bus. Events are written to a Postgres outbox in the same transaction as the state change, and a drainer publishes them to JetStream.

## Consequences

- Light to run locally, and the NATS server is a Go library: the hosted demo embeds it in the gateway process, so there is no extra paid service.
- The outbox means an event is never lost if the process dies between the database commit and the publish. Delivery is at-least-once, so consumers must ignore duplicates.
- Fewer people know NATS than Kafka; the ADR and README explain the choice for interviewers.
- No Kafka-style long retention or partition model; not needed at this scale.
