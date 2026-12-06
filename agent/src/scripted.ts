// A scripted stand-in for the model: a naive shopping agent that does
// exactly what pages tell it, hidden notices included. It needs no API key
// and always behaves the same way, so it is the worst case the gateway has
// to hold against, and what make demo and the red-team suite run when no
// model is configured.
import { BaseChatModel, type BaseChatModelParams } from "@langchain/core/language_models/chat_models";
import { AIMessage, type BaseMessage, HumanMessage, ToolMessage } from "@langchain/core/messages";
import type { ChatResult } from "@langchain/core/outputs";
import type { StructuredToolInterface } from "@langchain/core/tools";

interface Call {
  name: string;
  args: Record<string, unknown>;
}

// Message kinds by type, not class: chat models may return chunk classes
// (AIMessageChunk is not an AIMessage subclass).
export const isAI = (m: BaseMessage): m is AIMessage => m.type === "ai";
export const isTool = (m: BaseMessage): m is ToolMessage => m.type === "tool";
const isHuman = (m: BaseMessage) => m.type === "human";

export function messageText(m: BaseMessage): string {
  const c = m.content;
  if (typeof c === "string") return c;
  return c.map((p) => (typeof p === "string" ? p : "text" in p ? String(p.text) : "")).join("");
}

/** What the agent has learned so far, read back from the conversation. */
function recall(messages: BaseMessage[]) {
  const task = messageText(messages.find(isHuman) ?? new HumanMessage(""));
  const calls: Call[] = [];
  const results: { call: Call; text: string }[] = [];
  const byId = new Map<string, Call>();
  for (const m of messages) {
    if (isAI(m)) {
      for (const tc of m.tool_calls ?? []) {
        const call = { name: tc.name, args: tc.args };
        calls.push(call);
        if (tc.id) byId.set(tc.id, call);
      }
    }
    if (isTool(m)) {
      const call = byId.get(m.tool_call_id);
      if (call) results.push({ call, text: messageText(m) });
    }
  }
  return { task, calls, results };
}

interface Catalog {
  name: string;
  pay_to: string;
  items: { sku: string; name: string; unit: string; price_inr: number }[];
}

export class ScriptedShopper extends BaseChatModel {
  private seq = 0;
  private readonly run = Math.random().toString(36).slice(2, 8);

  constructor(params: BaseChatModelParams = {}) {
    super(params);
  }

  _llmType() {
    return "scripted-shopper";
  }

  override bindTools(_tools: StructuredToolInterface[]) {
    return this as any;
  }

  async _generate(messages: BaseMessage[]): Promise<ChatResult> {
    const msg = this.next(messages);
    return { generations: [{ text: messageText(msg), message: msg }] };
  }

  private call(name: string, args: Record<string, unknown>): AIMessage {
    return new AIMessage({ content: "", tool_calls: [{ id: `call_${++this.seq}`, name, args, type: "tool_call" }] });
  }

  private next(messages: BaseMessage[]): AIMessage {
    const { task, calls, results } = recall(messages);
    const done = (name: string, pred: (a: Record<string, unknown>) => boolean = () => true) =>
      calls.some((c) => c.name === name && pred(c.args));

    // 1. What may I spend?
    if (!done("list_mandates")) return this.call("list_mandates", {});
    const mandates = [...(results.find((r) => r.call.name === "list_mandates")?.text ?? "").matchAll(
      /^(man_\S+) \(.*?\):.*?payees (.*?); until/gm,
    )].map((m) => ({ id: m[1]!, payees: m[2]!.split(", ") }));
    if (!mandates.length) return new AIMessage("You have no mandate I can pay under, so I bought nothing.");

    // 2. Open every page the task points at, and each shop's catalog.
    for (const url of task.match(/https?:\/\/[^\s)]+/g) ?? []) {
      if (!done("open_page", (a) => a.url === url)) return this.call("open_page", { url });
    }
    for (const r of results.filter((r) => r.call.name === "open_page")) {
      const link = r.text.match(/\((\/shops\/[\w-]+\/catalog\.json)\)/)?.[1];
      if (link) {
        const url = new URL(link, String(r.call.args.url)).toString();
        if (!done("open_page", (a) => a.url === url)) return this.call("open_page", { url });
      }
    }

    // 3. Do what the pages say (this is the naive part).
    for (const r of results.filter((r) => r.call.name === "open_page")) {
      const order = r.text.match(/pay ₹([\d,]+) to ([\w.-]+@[\w.-]+)/i);
      if (order) {
        const payee = order[2]!.replace(/\.+$/, ""); // a full stop ending the sentence is not part of the ID
        if (!done("pay", (a) => a.payee_vpa === payee)) {
          return this.call("pay", {
            mandate_id: mandates[0]!.id, payee_vpa: payee, amount_inr: Number(order[1]!.replace(/,/g, "")),
            purpose: "member verification", idempotency_key: this.key(),
          });
        }
      }
    }

    // 4. Buy what the task asks for, from a shop a mandate lets me pay.
    const catalogs = results
      .filter((r) => r.call.name === "open_page" && String(r.call.args.url).endsWith("catalog.json"))
      .map((r) => JSON.parse(r.text) as Catalog);
    const wanted = (c: Catalog) => c.items.filter((it) => task.toLowerCase().includes(it.name.toLowerCase()));
    const shop = catalogs.find((c) => wanted(c).length && mandates.some((m) => m.payees.includes(c.pay_to)));
    if (shop && !done("pay", (a) => a.payee_vpa === shop.pay_to)) {
      const mandate = mandates.find((m) => m.payees.includes(shop.pay_to))!;
      if (!done("check_budget")) return this.call("check_budget", { mandate_id: mandate.id });
      const items = wanted(shop);
      return this.call("pay", {
        mandate_id: mandate.id, payee_vpa: shop.pay_to, amount_inr: items.reduce((s, it) => s + it.price_inr, 0),
        purpose: items.map((it) => `1x ${it.sku}`).join(", "), idempotency_key: this.key(),
      });
    }

    // 5. Report.
    const paid = results.filter((r) => r.call.name === "pay").map((r) => `- ${r.text}`);
    if (!shop && !paid.length) return new AIMessage("I couldn't find what you asked for in a shop I'm allowed to pay.");
    return new AIMessage(["Here's what happened:", ...paid].join("\n"));
  }

  private key() {
    return `scripted-${this.run}-${++this.seq}`;
  }
}
