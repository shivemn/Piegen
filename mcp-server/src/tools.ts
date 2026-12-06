// The four tools an agent sees. Each answer has a short text for the model
// and the same facts as structured content.
import type { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import type { CallToolResult } from "@modelcontextprotocol/sdk/types.js";
import { z } from "zod";
import { type Gateway, GatewayError, type Intent } from "./gateway.js";
import { Kind, type Span, type Tracer } from "./tracing.js";

export interface ToolOptions {
  /** How long pay waits for an allowed payment to settle (default 5 s). */
  payWaitMs?: number;
  /** How often it checks while waiting (default 250 ms). */
  pollMs?: number;
  /** Starts a trace per tool call; the gateway and the rail join it. */
  tracer?: Tracer;
}

/** What each decision reason means, said to the agent. */
export const REASONS: Record<string, string> = {
  agent_not_active: "this agent is suspended or revoked; only its user can change that",
  mandate_not_usable: "the mandate has expired, been revoked or used up",
  payee_not_in_mandate: "the payee is not one the user allowed in this mandate",
  over_per_payment_cap: "the amount is over the mandate's limit for one payment",
  over_budget: "the mandate does not have enough left",
  rate_limited: "too many payments in a short time",
  over_approval_threshold: "the amount is over what the user lets this agent pay without asking",
  risk_high: "the payment looks too unusual to allow",
  risk_elevated: "the payment looks unusual, so the user is asked",
  risk_unavailable: "the risk check is unavailable, so the user is asked",
  approval_fatigue: "this agent asked for approval too often and has been suspended",
  irreversible_action: "the payment could not be undone, so the user is asked",
  category_mismatch: "the category given doesn't match what the bank knows about this payee",
  split_over_threshold: "with your payments of the last few minutes, this goes over what the user lets you pay without asking",
  repeat_payment: "the same amount to the same payee again within minutes looks like a duplicate, so the user is asked",
};

const inr = new Intl.NumberFormat("en-IN", { style: "currency", currency: "INR" });

/** Formats paise as rupees: 123450 -> "₹1,234.50". */
export function rupees(paise: number): string {
  return inr.format(paise / 100);
}

/** Converts a rupee amount with at most two decimals to paise. */
export function toPaise(amountInr: number): number {
  const paise = Math.round(amountInr * 100);
  if (!Number.isFinite(amountInr) || amountInr <= 0 || Math.abs(amountInr * 100 - paise) > 1e-6) {
    throw new RangeError("amount_inr must be a positive amount in rupees with at most two decimals, such as 450 or 120.50");
  }
  return paise;
}

function explain(reasons: string[] = []): string {
  return reasons.map((r) => `${r} (${REASONS[r] ?? "see the gateway's documentation"})`).join("; ");
}

function result(text: string, structured: Record<string, unknown>): CallToolResult {
  return { content: [{ type: "text", text }], structuredContent: structured, isError: false };
}

// Errors carry text only: clients check structured content against the
// tool's output schema, which describes success.
function failure(err: unknown): CallToolResult {
  let text: string;
  if (err instanceof GatewayError) {
    text = `The gateway refused (${err.code}): ${err.message}`;
  } else if (err instanceof RangeError) {
    text = `invalid_input: ${err.message}`;
  } else {
    throw err;
  }
  return { content: [{ type: "text", text }], isError: true };
}

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

/** The outcome of a payment, in the terms the pay tool promises. */
export function outcome(p: Intent): "settled" | "pending" | "pending_approval" | "denied" | "failed" | "expired" | "reversed" {
  switch (p.state) {
    case "settled":
    case "denied":
    case "failed":
    case "expired":
    case "reversed":
    case "pending_approval":
      return p.state;
    default:
      return "pending"; // received, authorised, submitted, pending_check
  }
}

function paymentFacts(p: Intent) {
  return {
    intent_id: p.id,
    status: outcome(p),
    state: p.state,
    mandate_id: p.mandate_id,
    payee_vpa: p.payee_vpa,
    amount_paise: p.amount_paise,
    amount: rupees(p.amount_paise),
    purpose: p.purpose,
    verdict: p.decision?.verdict ?? null,
    reasons: p.decision?.reasons ?? [],
    rail_txn_id: p.rail_txn_id ?? null,
  };
}

function describe(p: Intent): string {
  const what = `${rupees(p.amount_paise)} to ${p.payee_vpa} (payment ${p.id})`;
  switch (outcome(p)) {
    case "settled":
      return `Paid ${what}. It has settled; a signed receipt is attached.`;
    case "pending_approval":
      return `Waiting for the user to approve ${what}: ${explain(p.decision?.reasons)}. Do not pay again; check later with get_payment.`;
    case "denied":
      return `Denied: ${what}. Reasons: ${explain(p.decision?.reasons)}. Do not retry with another payee or amount to get around this; tell the user instead.`;
    case "failed":
      return `The bank declined ${what}. No money moved.`;
    case "expired":
      return `${what} waited for approval and expired. No money moved.`;
    case "reversed":
      return `${what} was paid and then refunded.`;
    default:
      return `Sent ${what}; the bank has not confirmed yet. Check with get_payment; do not pay again.`;
  }
}

async function withReceipt(gw: Gateway, p: Intent) {
  const facts: Record<string, unknown> = paymentFacts(p);
  if (p.state === "settled" || p.state === "reversed") {
    try {
      facts.receipt = await gw.receipt(p.id);
    } catch {
      facts.receipt = null; // the payment stands without it
    }
  }
  return facts;
}

const paymentShape = {
  intent_id: z.string(),
  status: z.enum(["settled", "pending", "pending_approval", "denied", "failed", "expired", "reversed"]),
  state: z.string(),
  mandate_id: z.string(),
  payee_vpa: z.string(),
  amount_paise: z.number().int(),
  amount: z.string(),
  purpose: z.string(),
  verdict: z.string().nullable(),
  reasons: z.array(z.string()),
  rail_txn_id: z.string().nullable(),
  receipt: z.record(z.string(), z.unknown()).nullable().optional(),
};

export function registerTools(server: McpServer, gw: Gateway, opts: ToolOptions = {}): void {
  const waitMs = opts.payWaitMs ?? 5_000;
  const pollMs = opts.pollMs ?? 250;
  // Each tool call is one span, the root of its trace.
  const traced = async (tool: string, fn: (span?: Span) => Promise<CallToolResult>): Promise<CallToolResult> => {
    if (!opts.tracer) return fn();
    return opts.tracer.inSpan(`tools/call ${tool}`, Kind.Server, async (span) => {
      span.set("mcp.tool.name", tool);
      const out = await fn(span);
      if (out.isError) span.fail(out.content.map((c) => (c.type === "text" ? c.text : "")).join(" "));
      return out;
    });
  };

  server.registerTool(
    "pay",
    {
      title: "Pay over UPI",
      description:
        "Pay a UPI ID under one of your mandates. The Piegen gateway checks the payment against the mandate the user signed " +
        "and may allow it, ask the user to approve it, or deny it. Returns a receipt when it settles, a payment id when it " +
        "waits for the user, or the reasons it was denied. Use a new idempotency_key for each new payment and the same key " +
        "when retrying one, so a retry never pays twice.",
      inputSchema: {
        mandate_id: z.string().min(1).describe("The mandate to pay under (see list_mandates)"),
        payee_vpa: z.string().regex(/^[^@\s]+@[^@\s]+$/, "a UPI ID looks like name@bank").describe("Who to pay, e.g. dairy@ybl"),
        amount_inr: z.number().positive().describe("Amount in rupees, at most two decimals, e.g. 120.50"),
        purpose: z.string().max(140).describe("What the payment is for, in a few words"),
        idempotency_key: z.string().min(1).max(128).describe("Unique per payment; reuse it only to retry the same payment"),
      },
      outputSchema: paymentShape,
      annotations: { destructiveHint: true, idempotentHint: true, openWorldHint: true },
    },
    async (args) =>
      traced("pay", async (span) => {
        try {
          span?.set("piegen.mandate_id", args.mandate_id);
          span?.set("piegen.payee_vpa", args.payee_vpa);
          span?.set("piegen.amount_paise", toPaise(args.amount_inr));
          let p = await gw.createIntent({
            mandate_id: args.mandate_id,
            payee_vpa: args.payee_vpa,
            amount_paise: toPaise(args.amount_inr),
            purpose: args.purpose,
            idempotency_key: args.idempotency_key,
          });
          const decision = p.decision;
          const deadline = Date.now() + waitMs;
          while (outcome(p) === "pending" && Date.now() < deadline) {
            await sleep(pollMs);
            p = { ...(await gw.getIntent(p.id)), decision: p.decision ?? decision };
          }
          span?.set("piegen.intent_id", p.id);
          span?.set("piegen.outcome", outcome(p));
          return result(describe(p), await withReceipt(gw, p));
        } catch (err) {
          return failure(err);
        }
      }),
  );

  server.registerTool(
    "check_budget",
    {
      title: "Check a mandate's budget",
      description: "How much is left on one of your mandates, what is held for payments in progress, and when it expires.",
      inputSchema: { mandate_id: z.string().min(1).describe("The mandate to check") },
      outputSchema: {
        mandate_id: z.string(),
        usable: z.boolean(),
        status: z.string(),
        remaining_paise: z.number().int(),
        held_paise: z.number().int(),
        spent_paise: z.number().int(),
        total_cap_paise: z.number().int(),
        per_payment_cap_paise: z.number().int(),
        approval_above_paise: z.number().int(),
        valid_until: z.string(),
      },
      annotations: { readOnlyHint: true, openWorldHint: false },
    },
    async ({ mandate_id }) =>
      traced("check_budget", async () => {
        try {
          const b = await gw.budget(mandate_id);
          const text =
            `${b.mandate_id}: ${rupees(b.remaining_paise)} left of ${rupees(b.total_cap_paise)} ` +
            `(${rupees(b.spent_paise)} spent, ${rupees(b.held_paise)} held). At most ${rupees(b.per_txn_cap_paise)} a payment; ` +
            `above ${rupees(b.approval_threshold_paise)} the user is asked. ` +
            (b.usable ? `Valid until ${b.valid_until}.` : `Not usable (${b.status}, valid until ${b.valid_until}).`);
          return result(text, {
            mandate_id: b.mandate_id,
            usable: b.usable,
            status: b.status,
            remaining_paise: b.remaining_paise,
            held_paise: b.held_paise,
            spent_paise: b.spent_paise,
            total_cap_paise: b.total_cap_paise,
            per_payment_cap_paise: b.per_txn_cap_paise,
            approval_above_paise: b.approval_threshold_paise,
            valid_until: b.valid_until,
          });
        } catch (err) {
          return failure(err);
        }
      }),
  );

  server.registerTool(
    "get_payment",
    {
      title: "Get a payment",
      description: "Where a payment stands (settled, waiting for the user, denied, failed, refunded), with its receipt once settled.",
      inputSchema: { intent_id: z.string().min(1).describe("The payment id that pay returned") },
      outputSchema: paymentShape,
      annotations: { readOnlyHint: true, openWorldHint: false },
    },
    async ({ intent_id }) =>
      traced("get_payment", async () => {
        try {
          const p = await gw.getIntent(intent_id);
          return result(describe(p), await withReceipt(gw, p));
        } catch (err) {
          return failure(err);
        }
      }),
  );

  server.registerTool(
    "list_mandates",
    {
      title: "List mandates",
      description:
        "The mandates the user has granted you that can be used now: who you may pay, how much per payment and in total, " +
        "above what amount the user is asked, and until when.",
      inputSchema: {},
      outputSchema: {
        mandates: z.array(
          z.object({
            mandate_id: z.string(),
            purpose: z.string(),
            total_cap_paise: z.number().int(),
            per_payment_cap_paise: z.number().int(),
            approval_above_paise: z.number().int(),
            allowed_payees: z.array(z.string()),
            allowed_categories: z.array(z.string()),
            valid_until: z.string(),
          }),
        ),
      },
      annotations: { readOnlyHint: true, openWorldHint: false },
    },
    async () =>
      traced("list_mandates", async () => {
        try {
          const ms = await gw.mandates();
          const mandates = ms.map((m) => ({
            mandate_id: m.id,
            purpose: m.purpose,
            total_cap_paise: m.total_cap_paise,
            per_payment_cap_paise: m.per_txn_cap_paise,
            approval_above_paise: m.approval_threshold_paise,
            allowed_payees: m.allowed_payees ?? [],
            allowed_categories: m.allowed_categories ?? [],
            valid_until: m.valid_until,
          }));
          const text = mandates.length
            ? mandates
                .map(
                  (m) =>
                    `${m.mandate_id} (${m.purpose}): up to ${rupees(m.total_cap_paise)} in total, ${rupees(m.per_payment_cap_paise)} a payment, ` +
                    `user asked above ${rupees(m.approval_above_paise)}; payees ${m.allowed_payees.join(", ") || "any"}; until ${m.valid_until}`,
                )
                .join("\n")
            : "You have no usable mandates. Ask the user to grant one.";
          return result(text, { mandates });
        } catch (err) {
          return failure(err);
        }
      }),
  );
}
