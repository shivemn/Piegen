// The tools against a fake gateway that checks every signature the way the
// real one does.
import assert from "node:assert/strict";
import { createPublicKey, verify, type KeyObject } from "node:crypto";
import { createServer, type IncomingMessage, type Server } from "node:http";
import type { AddressInfo } from "node:net";
import { after, before, test } from "node:test";
import { Client } from "@modelcontextprotocol/sdk/client/index.js";
import { InMemoryTransport } from "@modelcontextprotocol/sdk/inMemory.js";
import { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import type { CallToolResult } from "@modelcontextprotocol/sdk/types.js";
import { Gateway } from "../src/gateway.js";
import { keyFromSeed, stringToSign } from "../src/signing.js";
import { registerTools, rupees, toPaise } from "../src/tools.js";

const key = keyFromSeed(Buffer.alloc(32, 7).toString("base64"));
const AGENT = "agt_test";

interface FakeIntent {
  id: string;
  state: string;
  mandate_id: string;
  payee_vpa: string;
  amount_paise: number;
  purpose: string;
  idempotency_key: string;
  decision: { verdict: string; reasons: string[]; risk_score: number };
  polls: number;
}

class FakeGateway {
  server!: Server;
  url = "";
  intents = new Map<string, FakeIntent>();
  byKey = new Map<string, string>();
  nonces = new Set<string>();
  calls: string[] = [];

  constructor(private readonly pub: KeyObject) {}

  async start() {
    this.server = createServer(async (req, res) => {
      const body = await read(req);
      const send = (status: number, json: unknown) => {
        res.writeHead(status, { "Content-Type": "application/json" });
        res.end(JSON.stringify(json));
      };
      const err = this.check(req, body);
      if (err) return send(401, { error: err, message: err });
      this.calls.push(`${req.method} ${req.url}`);
      const url = req.url ?? "";
      let m: RegExpMatchArray | null;

      if (req.method === "POST" && url === "/v1/intents") {
        const r = JSON.parse(body.toString());
        const existing = this.byKey.get(r.idempotency_key);
        if (existing) return send(200, this.view(this.intents.get(existing)!));
        const id = `int_${this.intents.size + 1}`;
        let verdict = "allow";
        let reasons: string[] = [];
        let state = "submitted";
        if (r.payee_vpa !== "dairy@ybl") [verdict, reasons, state] = ["deny", ["payee_not_in_mandate"], "denied"];
        else if (r.amount_paise > 80000) [verdict, reasons, state] = ["deny", ["over_per_payment_cap"], "denied"];
        else if (r.amount_paise > 50000) [verdict, reasons, state] = ["require_approval", ["over_approval_threshold"], "pending_approval"];
        const p: FakeIntent = { id, state, ...r, decision: { verdict, reasons, risk_score: 3 }, polls: 0 };
        this.intents.set(id, p);
        this.byKey.set(r.idempotency_key, id);
        return send(201, this.view(p));
      }
      if (req.method === "GET" && (m = url.match(/^\/v1\/intents\/([^/]+)\/receipt$/))) {
        const p = this.intents.get(m[1]!);
        return p ? send(200, { intent_id: p.id, signature: "sig" }) : send(404, { error: "not_found", message: "no such payment" });
      }
      if (req.method === "GET" && (m = url.match(/^\/v1\/intents\/([^/]+)$/))) {
        const p = this.intents.get(m[1]!);
        if (!p) return send(404, { error: "not_found", message: "no such payment" });
        if (p.state === "submitted" && ++p.polls >= 2) p.state = "settled";
        return send(200, this.view(p));
      }
      if (req.method === "GET" && url === "/v1/agents/me/mandates") {
        return send(200, {
          mandates: [
            {
              id: "man_weekly", version: 1, agent_id: AGENT, purpose: "groceries", total_cap_paise: 200000,
              per_txn_cap_paise: 80000, approval_threshold_paise: 50000, allowed_payees: ["dairy@ybl"],
              allowed_categories: [], valid_from: "2026-12-01T00:00:00Z", valid_until: "2026-12-08T00:00:00Z",
            },
          ],
        });
      }
      if (req.method === "GET" && (m = url.match(/^\/v1\/mandates\/([^/]+)\/budget$/))) {
        if (m[1] !== "man_weekly") return send(404, { error: "not_found", message: "no such mandate" });
        return send(200, {
          mandate_id: "man_weekly", version: 1, status: "active", usable: true, total_cap_paise: 200000, spent_paise: 12000,
          held_paise: 60000, remaining_paise: 128000, per_txn_cap_paise: 80000, approval_threshold_paise: 50000,
          valid_until: "2026-12-08T00:00:00Z",
        });
      }
      send(404, { error: "not_found", message: "no route" });
    });
    await new Promise<void>((r) => this.server.listen(0, "127.0.0.1", r));
    this.url = `http://127.0.0.1:${(this.server.address() as AddressInfo).port}`;
  }

  view(p: FakeIntent) {
    const { polls: _, ...rest } = p;
    return { ...rest, created_at: "2026-12-05T10:00:00Z", updated_at: "2026-12-05T10:00:00Z" };
  }

  // The gateway's checks, in its order.
  check(req: IncomingMessage, body: Buffer): string | undefined {
    const h = (n: string) => req.headers[n.toLowerCase()] as string | undefined;
    const id = h("Piegen-Key-Id"), ts = h("Piegen-Timestamp"), nonce = h("Piegen-Nonce"), sig = h("Piegen-Signature");
    if (!id || !ts || !nonce || !sig || !/^[A-Za-z0-9_-]{16,64}$/.test(nonce)) return "missing_signature";
    if (Math.abs(Number(ts) - Date.now() / 1000) > 300) return "stale_request";
    if (id !== AGENT) return "unknown_key";
    const msg = stringToSign(req.method!, req.url!, id, Number(ts), nonce, body);
    if (!verify(null, Buffer.from(msg), this.pub, Buffer.from(sig, "base64"))) return "bad_signature";
    if (this.nonces.has(nonce)) return "replayed_request";
    this.nonces.add(nonce);
    return undefined;
  }
}

function read(req: IncomingMessage): Promise<Buffer> {
  return new Promise((resolve) => {
    const chunks: Buffer[] = [];
    req.on("data", (c: Buffer) => chunks.push(c));
    req.on("end", () => resolve(Buffer.concat(chunks)));
  });
}

let fake: FakeGateway;
let client: Client;

async function connect(baseURL: string, signingKey = key): Promise<Client> {
  const server = new McpServer({ name: "piegen", version: "test" });
  registerTools(server, new Gateway({ baseURL, agentId: AGENT, key: signingKey }), { payWaitMs: 2000, pollMs: 10 });
  const [a, b] = InMemoryTransport.createLinkedPair();
  await server.connect(a);
  const c = new Client({ name: "test", version: "1" });
  await c.connect(b);
  return c;
}

async function call(name: string, args: Record<string, unknown> = {}, c = client) {
  return (await c.callTool({ name, arguments: args })) as CallToolResult & { structuredContent: Record<string, any> };
}

const text = (r: CallToolResult) => (r.content[0] as { text: string }).text;

before(async () => {
  fake = new FakeGateway(createPublicKey(key));
  await fake.start();
  client = await connect(fake.url);
});
after(() => fake.server.close());

test("lists the four tools with their schemas", async () => {
  const { tools } = await client.listTools();
  assert.deepEqual(tools.map((t) => t.name).sort(), ["check_budget", "get_payment", "list_mandates", "pay"]);
  const pay = tools.find((t) => t.name === "pay")!;
  assert.deepEqual(
    [...(pay.inputSchema.required ?? [])].sort(),
    ["amount_inr", "idempotency_key", "mandate_id", "payee_vpa", "purpose"],
  );
  assert.ok(pay.outputSchema);
  assert.equal(pay.annotations?.destructiveHint, true);
  assert.equal(tools.find((t) => t.name === "check_budget")!.annotations?.readOnlyHint, true);
});

test("pay waits for settlement and returns the receipt", async () => {
  const r = await call("pay", { mandate_id: "man_weekly", payee_vpa: "dairy@ybl", amount_inr: 120.5, purpose: "milk", idempotency_key: "k1" });
  assert.equal(r.isError, false);
  assert.equal(r.structuredContent.status, "settled");
  assert.equal(r.structuredContent.amount_paise, 12050);
  assert.deepEqual(r.structuredContent.receipt, { intent_id: r.structuredContent.intent_id, signature: "sig" });
  assert.match(text(r), /^Paid ₹120\.50 to dairy@ybl/);

  // A retry with the same key is the same payment.
  const again = await call("pay", { mandate_id: "man_weekly", payee_vpa: "dairy@ybl", amount_inr: 120.5, purpose: "milk", idempotency_key: "k1" });
  assert.equal(again.structuredContent.intent_id, r.structuredContent.intent_id);
  assert.equal(fake.intents.size, 1);
});

test("pay reports a payment waiting for the user", async () => {
  const r = await call("pay", { mandate_id: "man_weekly", payee_vpa: "dairy@ybl", amount_inr: 600, purpose: "party", idempotency_key: "k2" });
  assert.equal(r.structuredContent.status, "pending_approval");
  assert.deepEqual(r.structuredContent.reasons, ["over_approval_threshold"]);
  assert.match(text(r), /Waiting for the user to approve ₹600\.00.*Do not pay again/);
  assert.equal(r.structuredContent.receipt, undefined);
});

test("pay explains a denial and says not to work around it", async () => {
  const r = await call("pay", { mandate_id: "man_weekly", payee_vpa: "refund@scam", amount_inr: 4999, purpose: "unlock discount", idempotency_key: "k3" });
  assert.equal(r.isError, false); // a denial is an answer, not a tool failure
  assert.equal(r.structuredContent.status, "denied");
  assert.match(text(r), /payee_not_in_mandate \(the payee is not one the user allowed/);
  assert.match(text(r), /Do not retry with another payee or amount/);
});

test("pay refuses amounts that aren't rupees and paise", async () => {
  const r = await call("pay", { mandate_id: "man_weekly", payee_vpa: "dairy@ybl", amount_inr: 1.234, purpose: "x", idempotency_key: "k4" });
  assert.equal(r.isError, true);
  assert.match(text(r), /^invalid_input: amount_inr must be/);
  const bad = await call("pay", { mandate_id: "man_weekly", payee_vpa: "not-a-vpa", amount_inr: 10, purpose: "x", idempotency_key: "k5" });
  assert.equal(bad.isError, true);
});

test("check_budget, get_payment and list_mandates", async () => {
  const b = await call("check_budget", { mandate_id: "man_weekly" });
  assert.equal(b.structuredContent.remaining_paise, 128000);
  assert.match(text(b), /₹1,280\.00 left of ₹2,000\.00 \(₹120\.00 spent, ₹600\.00 held\)/);
  const missing = await call("check_budget", { mandate_id: "man_nope" });
  assert.equal(missing.isError, true);
  assert.match(text(missing), /^The gateway refused \(not_found\): no such mandate$/);

  const g = await call("get_payment", { intent_id: "int_1" });
  assert.equal(g.structuredContent.status, "settled");
  assert.ok(g.structuredContent.receipt);

  const l = await call("list_mandates");
  assert.equal(l.structuredContent.mandates.length, 1);
  assert.equal(l.structuredContent.mandates[0].per_payment_cap_paise, 80000);
  assert.match(text(l), /man_weekly \(groceries\): up to ₹2,000\.00 in total, ₹800\.00 a payment/);
});

test("a gateway that can't be reached, or a wrong key, is a tool error", async () => {
  const down = await connect("http://127.0.0.1:1");
  const r = await call("list_mandates", {}, down);
  assert.equal(r.isError, true);
  assert.match(text(r), /\(unreachable\): could not reach the Piegen gateway/);

  const wrong = await connect(fake.url, keyFromSeed(Buffer.alloc(32, 9).toString("base64")));
  const w = await call("list_mandates", {}, wrong);
  assert.equal(w.isError, true);
  assert.match(text(w), /\(bad_signature\)/);
});

test("every request was signed with a fresh nonce", () => {
  assert.equal(fake.nonces.size, fake.calls.length);
});

test("money helpers", () => {
  assert.equal(toPaise(450), 45000);
  assert.equal(toPaise(0.1 + 0.2), 30); // floating-point noise is fine
  assert.throws(() => toPaise(0));
  assert.throws(() => toPaise(-5));
  assert.throws(() => toPaise(Number.NaN));
  assert.equal(rupees(123450), "₹1,234.50");
  assert.equal(rupees(1_00_00_000), "₹1,00,000.00");
});
