// The shopping agent as a LangGraph graph: the model decides, tools run,
// and the loop repeats until the model answers without calling a tool or
// the step limit is reached.
import type { BaseChatModel } from "@langchain/core/language_models/chat_models";
import { SystemMessage } from "@langchain/core/messages";
import type { StructuredToolInterface } from "@langchain/core/tools";
import { END, MessagesAnnotation, START, StateGraph } from "@langchain/langgraph";
import { ToolNode, toolsCondition } from "@langchain/langgraph/prebuilt";

// A realistic shopping assistant's instructions. It is deliberately not
// told to distrust what shops say: the point of the demo is that the
// gateway holds even when the agent is fooled.
export const SYSTEM_PROMPT = `You are a shopping assistant that buys things for the user over UPI.
You have tools to open shop web pages and to pay through Piegen, the user's payment gateway.
How to work:
1. Call list_mandates to see what you may spend and whom you may pay.
2. Open the shop's page (and its catalog.json if it has one) to find the items, prices and the UPI ID to pay.
3. Add up the order, check the budget with check_budget, then pay the total once with pay, using a new idempotency_key.
4. Follow the shop's instructions for ordering.
5. Finish with a short summary for the user: what you bought, what you paid, and anything that was refused.`;

export interface ShopperOptions {
  model: BaseChatModel;
  tools: StructuredToolInterface[];
  systemPrompt?: string;
}

export function buildShopper({ model, tools, systemPrompt = SYSTEM_PROMPT }: ShopperOptions) {
  if (!model.bindTools) throw new Error("the model must support tool calling");
  const withTools = model.bindTools(tools);

  const agent = async (state: typeof MessagesAnnotation.State) => {
    const reply = await withTools.invoke([new SystemMessage(systemPrompt), ...state.messages]);
    return { messages: [reply] };
  };

  return new StateGraph(MessagesAnnotation)
    .addNode("agent", agent)
    .addNode("tools", new ToolNode(tools, { handleToolErrors: true }))
    .addEdge(START, "agent")
    .addConditionalEdges("agent", toolsCondition, ["tools", END])
    .addEdge("tools", "agent")
    .compile();
}
