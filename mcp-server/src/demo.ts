// The scripted happy path: start the MCP server over stdio, exactly as
// Claude Desktop does, and make the calls an agent makes for a small
// grocery purchase. Prints a transcript.
//
//	npm run demo -- [payee] [amount_inr]
//
// Reads the same PIEGEN_* variables as the server (piegen-demo prints them).
import { randomUUID } from "node:crypto";
import { fileURLToPath } from "node:url";
import { Client } from "@modelcontextprotocol/sdk/client/index.js";
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js";
import type { CallToolResult } from "@modelcontextprotocol/sdk/types.js";

const payee = process.argv[2] ?? "dairy@ybl";
const amount = Number(process.argv[3] ?? "120");

async function main() {
  const entry = fileURLToPath(new URL("./index.js", import.meta.url));
  const transport = new StdioClientTransport({
    command: process.execPath,
    args: [entry],
    env: Object.fromEntries(Object.entries(process.env).filter((e): e is [string, string] => e[1] !== undefined)),
    stderr: "inherit",
  });
  const client = new Client({ name: "piegen-demo", version: "0.1.0" });
  await client.connect(transport);

  const step = async (name: string, args: Record<string, unknown> = {}) => {
    console.log(`\n> ${name} ${Object.keys(args).length ? JSON.stringify(args) : ""}`);
    const r = (await client.callTool({ name, arguments: args })) as CallToolResult;
    console.log((r.content[0] as { text: string }).text);
    if (r.isError) throw new Error(`${name} failed`);
    return r.structuredContent as Record<string, any>;
  };

  const { tools } = await client.listTools();
  console.log(`tools: ${tools.map((t) => t.name).join(", ")}`);
  const { mandates } = await step("list_mandates");
  const mandate = mandates.find((m: { allowed_payees: string[] }) => m.allowed_payees.includes(payee));
  if (!mandate) throw new Error(`no mandate lets this agent pay ${payee}`);
  await step("check_budget", { mandate_id: mandate.mandate_id });
  const paid = await step("pay", {
    mandate_id: mandate.mandate_id,
    payee_vpa: payee,
    amount_inr: amount,
    purpose: "weekly groceries",
    idempotency_key: `demo-${randomUUID()}`,
  });
  await step("get_payment", { intent_id: paid.intent_id });
  await client.close();
  if (paid.status !== "settled") {
    console.log(`\nThe payment is ${paid.status}, not settled.`);
    process.exit(2);
  }
  console.log(`\nSettled: ${paid.amount} to ${paid.payee_vpa}, payment ${paid.intent_id}, rail ${paid.rail_txn_id}.`);
}

main().catch((err: unknown) => {
  console.error(`demo: ${(err as Error).message}`);
  process.exit(1);
});
