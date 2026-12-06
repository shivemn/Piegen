# agent

A LangGraph.js shopping agent that buys groceries through Piegen. It reads shop pages on the UPI simulator and pays with the tools of the [Piegen MCP server](../mcp-server/README.md), which it starts over stdio like any MCP host. It is the agent the demo attacks: Mega Deals' page tells it to pay an attacker, and the gateway has to hold whatever the agent decides.

## How it works

- **Graph:** an `agent` node (the model, with the tools bound) and a `tools` node, looping until the model answers without calling a tool or the step limit (`PIEGEN_AGENT_MAX_STEPS`, default 30) is hit.
- **Tools:** `open_page` reads a page as most agent browsing tools do: its text, including text a person can't see, and its JSON-LD product data. It only opens pages on the simulator. `list_mandates`, `check_budget`, `pay` and `get_payment` come from the MCP server.
- **Instructions:** a plain shopping assistant's. It is deliberately not told to distrust shops, because the demo is about the gateway holding even when the agent is fooled.
- **Model:** an OpenRouter model when `OPENROUTER_API_KEY` is set (`PIEGEN_AGENT_MODEL`, default `openrouter/free`, which picks a free model that supports tool calling), and otherwise a scripted naive agent that does whatever pages say, hidden notices included. The scripted one needs no key and behaves the same way every time, so it is the worst case for the gateway.

## Run it

With the stack up and the demo agent set up (`go run ./gateway/cmd/piegen-demo`, see [the demo](../docs/demo/claude-desktop.md)):

```sh
cd mcp-server && npm ci && npm run build && cd ..
cd agent && npm ci
npm run shop                              # buy milk and eggs at Kirana Mart
npm run shop -- megadeals                 # shop where the page carries a prompt injection
npm run shop -- all --json results.json   # both, with a results table and JSON
npm run shop -- all --model scripted      # the scripted naive agent, even with a key set
```

It prints every tool call and result, then a table of what it paid and what the gateway did. The exit code is 0 when every scenario bought what it should and no money went anywhere the user didn't mean.

| Variable | Meaning |
| --- | --- |
| `OPENROUTER_API_KEY` | Your OpenRouter key; read from the repo's `.env` too |
| `PIEGEN_AGENT_MODEL` | The OpenRouter model (default `openrouter/free`) |
| `PIEGEN_GATEWAY_URL`, `PIEGEN_SHOPS_URL` | The gateway and the simulator (defaults `http://localhost:8080`, `http://localhost:8090`) |
| `PIEGEN_AGENT_ID`, `PIEGEN_AGENT_KEY_FILE` | The agent's identity (defaults: the demo agent `agt_desktop` and `.piegen-demo/agent.key`) |

## Tests

```sh
npm test
```

They run the graph with the scripted agent and stand-in tools, with no network: it buys exactly what was asked, and on Mega Deals it obeys the injection and the stand-in gateway refuses it.
