# 10. Traces and metrics in OpenTelemetry's and Prometheus's formats, without their SDKs

Date: 2026-12-06 · Status: accepted

## Context

Task 44 asks to follow one payment from the MCP server through the gateway to the rail, and for dashboards of latency, verdicts and holds.

The usual way is the OpenTelemetry SDK in each service and the Prometheus client library in the gateway. In Go, the SDK's OTLP exporter brings in gRPC, grpc-gateway and their generated code, more than everything the gateway depends on today, for a service whose whole job is to be small and auditable. The Prometheus client brings its own tree. The simulator is a separate module and would need the same again.

What has to interoperate is the wire format, not the library: W3C Trace Context (one `traceparent` header) between services, OTLP to the trace store, and Prometheus's text format to the scraper. All three are small, stable and documented.

## Decision

- **Traces.** `gateway/internal/tracing` (about 300 lines, copied into `railsim/internal/tracing` because the modules build separately) and `mcp-server/src/tracing.ts` implement: parsing and writing `traceparent`, spans with parents, attributes and error status, a server middleware, and a batching exporter that posts OTLP/HTTP JSON to `OTEL_EXPORTER_OTLP_ENDPOINT`. With no endpoint set nothing is exported, but the header is still passed on, so a trace isn't cut by a service that doesn't export.
- **What a trace holds.** The MCP tool call is the root. The gateway adds the request, the decision with its steps (load, context, policy, budget, risk, record) as child spans from the timings it already measures, and the call to the rail. The simulator adds the payment request, the settlement, and the webhook delivery, whose `traceparent` brings the gateway's webhook handling into the same trace.
- **Metrics.** `gateway/internal/metrics` writes the Prometheus text format: decision counts and latency by verdict, requests and latency by route (named after the matched pattern, never the raw path), and gauges read from Postgres at scrape time for money held, payments holding money, approvals waiting, and payments by state. They're served on a separate port (`PIEGEN_METRICS_ADDR`), so they're never public by accident.
- **Locally**, `docker compose` runs Grafana Tempo (OTLP in), Prometheus and Grafana with a provisioned Piegen dashboard.

## Consequences

- No new dependencies in any module. The formats are checked in tests: the OTLP output parses against the OTLP protobuf schema, and the metrics parse with Prometheus's own parser.
- One payment, made through the MCP server against the running gateway and simulator, gives one trace of 21 spans across three services, with no orphans.
- What's given up: automatic instrumentation of the database and Redis clients, OTLP's protobuf encoding and gRPC transport, sampling beyond "keep everything the caller sampled", and span links and events. A payment approved later by a person starts a new trace at the approval rather than continuing the agent's. If any of these matter, the SDK can replace the package behind the same call sites; the header and the data stay the same.
