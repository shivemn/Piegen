// The agent's tools: open_page for reading shops, and the Piegen MCP
// server's payment tools, loaded over stdio exactly as any MCP host does.
import { fileURLToPath } from "node:url";
import { tool } from "@langchain/core/tools";
import { MultiServerMCPClient } from "@langchain/mcp-adapters";
import { z } from "zod";
import { PageError, readPage } from "./page.js";

export function openPageTool(allowedHosts: string[], fetchImpl?: typeof fetch) {
  return tool(
    async ({ url }) => {
      try {
        return await readPage(url, allowedHosts, fetchImpl);
      } catch (err) {
        if (err instanceof PageError) return `Could not open the page: ${err.message}`;
        return `Could not open the page: ${(err as Error).message}`;
      }
    },
    {
      name: "open_page",
      description: "Open a web page (a shop page or its catalog.json) and read its text.",
      schema: z.object({ url: z.string().describe("The full URL, e.g. http://localhost:8090/shops/kirana") }),
    },
  );
}

export interface PiegenConfig {
  gatewayURL: string;
  agentId: string;
  agentKeyFile: string;
  /** The built MCP server (default: ../mcp-server/dist/src/index.js next to this package). */
  serverEntry?: string;
}

/** Starts the Piegen MCP server and returns its tools and a way to stop it. */
export async function piegenTools(cfg: PiegenConfig) {
  const entry = cfg.serverEntry ?? fileURLToPath(new URL("../../../mcp-server/dist/src/index.js", import.meta.url));
  const client = new MultiServerMCPClient({
    mcpServers: {
      piegen: {
        transport: "stdio",
        command: process.execPath,
        args: [entry],
        env: {
          PIEGEN_GATEWAY_URL: cfg.gatewayURL,
          PIEGEN_AGENT_ID: cfg.agentId,
          PIEGEN_AGENT_KEY_FILE: cfg.agentKeyFile,
          PATH: process.env.PATH ?? "",
        },
        stderr: "ignore",
      },
    },
    prefixToolNameWithServerName: false,
    throwOnLoadError: true,
  });
  const tools = await client.getTools();
  return { tools, close: () => client.close() };
}
