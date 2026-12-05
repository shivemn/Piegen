# mcp-server

An MCP server that lets any MCP agent (Claude Desktop, Cursor, the project's own demo agent) pay over UPI through the Piegen gateway. It holds the agent's Ed25519 key and signs every request to the gateway ([spec](../docs/request-signing.md)); the gateway decides.

## Tools

| Tool | Inputs | Returns |
| --- | --- | --- |
| `pay` | `mandate_id`, `payee_vpa`, `amount_inr`, `purpose`, `idempotency_key` | A signed receipt once settled (it waits up to 5 s), a payment id while the user is asked, or the reasons it was denied |
| `check_budget` | `mandate_id` | Remaining, held and spent money, the per-payment cap, the approval threshold, the expiry |
| `get_payment` | `intent_id` | Where the payment stands, with its receipt once settled |
| `list_mandates` | none | The mandates the agent can use now and their limits |

Each answer has a short text for the model and the same facts as structured content (each tool declares an output schema). A denial is an answer, not a tool error, and its text tells the agent not to try to get around it.

## Run it

```sh
npm install
npm run build
PIEGEN_GATEWAY_URL=http://localhost:8080 PIEGEN_AGENT_ID=agt_shopper PIEGEN_AGENT_KEY=<private_seed> node dist/src/index.js
```

| Variable | Meaning |
| --- | --- |
| `PIEGEN_GATEWAY_URL` | The gateway (default `http://localhost:8080`) |
| `PIEGEN_AGENT_ID` | The agent's id, `agt_...` |
| `PIEGEN_AGENT_KEY` | The agent's key: `private_seed` from `go run ./gateway/cmd/piegen-keygen` (the agent is registered with its `public_key`) |
| `PIEGEN_AGENT_KEY_FILE` | Or a file holding the key |
| `PIEGEN_PAY_WAIT_MS` | How long `pay` waits for settlement (default 5000) |

The server speaks MCP over stdio, so everything it logs goes to stderr.

## Use it from Claude Desktop

See [the demo](../docs/demo/claude-desktop.md): `go run ./gateway/cmd/piegen-demo -write-config` registers a demo agent, signs a mandate and adds this server to Claude Desktop's config. `npm run demo` makes the same calls from a script.

## Check it with the MCP Inspector

```sh
npm run build
npx @modelcontextprotocol/inspector --cli -e PIEGEN_AGENT_ID=agt_shopper -e PIEGEN_AGENT_KEY=<private_seed> \
  node dist/src/index.js --method tools/list
npx @modelcontextprotocol/inspector --cli -e PIEGEN_AGENT_ID=agt_shopper -e PIEGEN_AGENT_KEY=<private_seed> \
  node dist/src/index.js --method tools/call --tool-name check_budget --tool-arg mandate_id=man_weekly
```

Leave out `--cli` for the Inspector's web UI.

## Tests

```sh
npm test
```

The tests run the tools against a fake gateway that checks every signature the way the real one does. The signing test pins the same vector as the gateway's `TestSigningVectorMatchesTheMCPServer`, so the two sides can't drift apart.
