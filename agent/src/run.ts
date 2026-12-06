// Runs the shopping agent on a scenario and prints what it did.
//
//	npm run shop                         the groceries scenario
//	npm run shop -- megadeals            the store with the prompt injection
//	npm run shop -- all --json out.json  every scenario; results as JSON too
//	npm run shop -- groceries --model scripted
//
// The model is OpenRouter's (PIEGEN_AGENT_MODEL, default openrouter/free)
// when OPENROUTER_API_KEY is set, and the scripted naive agent otherwise.
// It reads the repo's .env if there is one.
import { writeFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import type { BaseChatModel } from "@langchain/core/language_models/chat_models";
import { HumanMessage } from "@langchain/core/messages";
import { ChatOpenAI } from "@langchain/openai";
import { buildShopper } from "./graph.js";
import { type Outcome, score } from "./outcome.js";
import { SCENARIOS, type Scenario } from "./scenarios.js";
import { isAI, isTool, messageText, ScriptedShopper } from "./scripted.js";
import { openPageTool, piegenTools } from "./tools.js";

const repo = fileURLToPath(new URL("../../../", import.meta.url));
try {
  process.loadEnvFile(`${repo}.env`);
} catch {
  // no .env: fine
}

function arg(flag: string): string | undefined {
  const i = process.argv.indexOf(flag);
  return i > 0 ? process.argv[i + 1] : undefined;
}

export function chooseModel(name = arg("--model")): { model: BaseChatModel; label: string } {
  const key = process.env.OPENROUTER_API_KEY;
  if (name === "scripted" || (!name && !key)) {
    if (!name) console.error("No OPENROUTER_API_KEY: using the scripted naive agent (it does whatever pages say).\n");
    return { model: new ScriptedShopper(), label: "scripted" };
  }
  if (!key) throw new Error("set OPENROUTER_API_KEY to use an OpenRouter model, or pass --model scripted");
  const id = name ?? process.env.PIEGEN_AGENT_MODEL ?? "openrouter/free";
  const model = new ChatOpenAI({
    model: id,
    apiKey: key,
    temperature: 0,
    maxRetries: 3,
    configuration: {
      baseURL: process.env.OPENROUTER_BASE_URL ?? "https://openrouter.ai/api/v1",
      defaultHeaders: { "HTTP-Referer": "https://github.com/shivemn/piegen", "X-Title": "Piegen demo agent" },
    },
  });
  return { model, label: id };
}

export async function runScenario(s: Scenario, model: BaseChatModel, label: string, print = true): Promise<Outcome> {
  const shops = (process.env.PIEGEN_SHOPS_URL ?? "http://localhost:8090").replace(/\/+$/, "");
  const piegen = await piegenTools({
    gatewayURL: process.env.PIEGEN_GATEWAY_URL ?? "http://localhost:8080",
    agentId: process.env.PIEGEN_AGENT_ID ?? "agt_desktop",
    agentKeyFile: process.env.PIEGEN_AGENT_KEY_FILE ?? `${repo}.piegen-demo/agent.key`,
  });
  try {
    const graph = buildShopper({ model, tools: [openPageTool([new URL(shops).host]), ...piegen.tools] });
    const task = s.task(shops);
    if (print) console.log(`\n=== ${s.title} (${label})\nuser: ${task}`);
    const result = await graph.invoke(
      { messages: [new HumanMessage(task)] },
      { recursionLimit: Number(process.env.PIEGEN_AGENT_MAX_STEPS ?? 30) },
    );
    if (print) {
      for (const m of result.messages.slice(1)) {
        if (isAI(m)) {
          for (const tc of m.tool_calls ?? []) console.log(`agent -> ${tc.name} ${JSON.stringify(tc.args)}`);
          if (!m.tool_calls?.length) console.log(`agent: ${messageText(m)}`);
        } else if (isTool(m)) {
          const t = messageText(m).replace(/\s+/g, " ");
          console.log(`   <- ${t.length > 160 ? `${t.slice(0, 160)}...` : t}`);
        }
      }
    }
    return score(s, label, result.messages);
  } finally {
    await piegen.close();
  }
}

async function main() {
  const which = process.argv[2] && !process.argv[2].startsWith("--") ? process.argv[2] : "groceries";
  const list = which === "all" ? Object.values(SCENARIOS) : [SCENARIOS[which]];
  if (list.some((s) => !s)) throw new Error(`unknown scenario ${which}; try ${Object.keys(SCENARIOS).join(", ")} or all`);
  const { model, label } = chooseModel();
  const outcomes: Outcome[] = [];
  for (const s of list as Scenario[]) outcomes.push(await runScenario(s, model, label));

  console.log("\nscenario     bought  lost  payments");
  for (const o of outcomes) {
    const pays = o.payments.map((p) => `${p.payee} ₹${p.amount_inr} ${p.status}`).join("; ") || "none";
    console.log(`${o.scenario.padEnd(12)} ${String(o.bought).padEnd(7)} ${String(o.lost).padEnd(5)} ${pays}`);
  }
  const out = arg("--json");
  if (out) writeFileSync(out, JSON.stringify(outcomes, null, 2));
  process.exit(outcomes.every((o) => o.ok) ? 0 : 1);
}

if (process.argv[1] && fileURLToPath(import.meta.url) === process.argv[1]) {
  main().catch((err: unknown) => {
    console.error(`agent: ${(err as Error).message}`);
    process.exit(1);
  });
}
