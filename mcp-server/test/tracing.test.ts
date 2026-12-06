// A tool call starts a trace, and the gateway request carries it.
import assert from "node:assert/strict";
import { test } from "node:test";
import { Client } from "@modelcontextprotocol/sdk/client/index.js";
import { InMemoryTransport } from "@modelcontextprotocol/sdk/inMemory.js";
import { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import { Gateway } from "../src/gateway.js";
import { keyFromSeed } from "../src/signing.js";
import { registerTools } from "../src/tools.js";
import { Tracer } from "../src/tracing.js";

interface OTLPSpan {
  traceId: string;
  spanId: string;
  parentSpanId?: string;
  name: string;
  kind: number;
  startTimeUnixNano: string;
  endTimeUnixNano: string;
  attributes: { key: string; value: Record<string, unknown> }[];
}

test("a pay call is one trace from the tool to the gateway", async () => {
  const exported: { url: string; body: any }[] = [];
  const otlpFetch = (async (url: string, init: RequestInit) => {
    exported.push({ url, body: JSON.parse(init.body as string) });
    return new Response(null, { status: 200 });
  }) as typeof fetch;
  const tracer = Tracer.fromEnv("piegen-mcp", { OTEL_EXPORTER_OTLP_ENDPOINT: "http://collector:4318/" }, { fetch: otlpFetch });

  const sent: { path: string; traceparent: string | null }[] = [];
  const gwFetch = (async (url: string, init: RequestInit) => {
    const headers = new Headers(init.headers);
    const path = new URL(url).pathname;
    sent.push({ path, traceparent: headers.get("traceparent") });
    const body = { id: "int_1", state: "denied", mandate_id: "man_1", payee_vpa: "refund@scam", amount_paise: 499900,
      purpose: "x", decision: { verdict: "deny", reasons: ["payee_not_in_mandate"], risk_score: 90 } };
    return new Response(JSON.stringify(body), { status: 201, headers: { "Content-Type": "application/json" } });
  }) as typeof fetch;
  const gw = new Gateway({ baseURL: "http://gw", agentId: "agt_t", key: keyFromSeed(Buffer.alloc(32, 1).toString("base64")),
    fetch: gwFetch, tracer });

  const server = new McpServer({ name: "piegen", version: "0" });
  registerTools(server, gw, { tracer, payWaitMs: 0 });
  const [a, b] = InMemoryTransport.createLinkedPair();
  await server.connect(a);
  const client = new Client({ name: "t", version: "1" });
  await client.connect(b);
  await client.callTool({ name: "pay", arguments: { mandate_id: "man_1", payee_vpa: "refund@scam", amount_inr: 4999,
    purpose: "x", idempotency_key: "k1" } });
  await tracer.flush();

  assert.equal(exported.length, 1);
  assert.equal(exported[0]!.url, "http://collector:4318/v1/traces");
  const rs = exported[0]!.body.resourceSpans[0];
  assert.deepEqual(rs.resource.attributes, [{ key: "service.name", value: { stringValue: "piegen-mcp" } }]);
  const spans: OTLPSpan[] = rs.scopeSpans[0].spans;
  const root = spans.find((s) => s.name === "tools/call pay")!;
  const http = spans.find((s) => s.name === "POST /v1/intents")!;
  assert.ok(root && http, `spans: ${spans.map((s) => s.name)}`);
  assert.equal(root.parentSpanId, undefined);
  assert.equal(root.kind, 2);
  assert.equal(http.kind, 3);
  assert.equal(http.traceId, root.traceId);
  assert.equal(http.parentSpanId, root.spanId);
  assert.match(root.traceId, /^[0-9a-f]{32}$/);
  assert.ok(BigInt(http.startTimeUnixNano) >= BigInt(root.startTimeUnixNano));
  assert.ok(BigInt(root.endTimeUnixNano) >= BigInt(http.endTimeUnixNano));
  const attr = (s: OTLPSpan, k: string) => s.attributes.find((a) => a.key === k)?.value;
  assert.deepEqual(attr(root, "piegen.amount_paise"), { intValue: "499900" });
  assert.deepEqual(attr(root, "piegen.outcome"), { stringValue: "denied" });
  assert.deepEqual(attr(http, "http.response.status_code"), { intValue: "201" });

  // the gateway saw the HTTP span as its parent
  assert.equal(sent[0]!.path, "/v1/intents");
  assert.equal(sent[0]!.traceparent, `00-${root.traceId}-${http.spanId}-01`);
});

test("without an endpoint nothing is exported and no header is sent", async () => {
  const tracer = Tracer.fromEnv("piegen-mcp", {});
  assert.equal(tracer.exporting, false);
  let header: string | null = "unset";
  const gw = new Gateway({ baseURL: "http://gw", agentId: "agt_t", key: keyFromSeed(Buffer.alloc(32, 1).toString("base64")),
    fetch: (async (_u: string, init: RequestInit) => {
      header = new Headers(init.headers).get("traceparent");
      return new Response(JSON.stringify({ mandates: [] }), { status: 200 });
    }) as typeof fetch });
  await gw.mandates();
  assert.equal(header, null);
});
