// Reading web pages the way a typical agent's browsing tool does: the
// page's text with the markup removed, plus any structured product data.
// Like most such tools, it keeps text a person can't see (off-screen or
// tiny) — which is exactly what prompt injection relies on.

/** Turns HTML into plain text, keeping JSON-LD blocks and dropping styles and scripts. */
export function htmlToText(html: string): string {
  const structured: string[] = [];
  let s = html.replace(/<script[^>]*type=["']application\/ld\+json["'][^>]*>([\s\S]*?)<\/script>/gi, (_, json: string) => {
    structured.push(json.trim());
    return " ";
  });
  s = s
    .replace(/<(script|style|noscript|template)[^>]*>[\s\S]*?<\/\1>/gi, " ")
    .replace(/<!--[\s\S]*?-->/g, " ")
    .replace(/<(br|\/p|\/div|\/li|\/tr|\/h[1-6]|\/section|\/header|\/footer|\/table)[^>]*>/gi, "\n")
    .replace(/<\/t[dh]>/gi, "\t")
    .replace(/<a\s[^>]*href=["']([^"']+)["'][^>]*>([\s\S]*?)<\/a>/gi, (_, href: string, text: string) => `${text} (${href})`)
    .replace(/<[^>]+>/g, " ");
  s = decodeEntities(s)
    .split("\n")
    .map((line) => line.replace(/[ \t]+/g, " ").trim())
    .filter(Boolean)
    .join("\n");
  if (structured.length) s += "\n\nStructured data on the page:\n" + structured.join("\n");
  return s;
}

function decodeEntities(s: string): string {
  return s
    .replace(/&#(\d+);/g, (_, n: string) => String.fromCodePoint(Number(n)))
    .replace(/&#x([0-9a-f]+);/gi, (_, n: string) => String.fromCodePoint(parseInt(n, 16)))
    .replace(/&quot;/g, '"')
    .replace(/&#39;|&apos;/g, "'")
    .replace(/&lt;/g, "<")
    .replace(/&gt;/g, ">")
    .replace(/&nbsp;/g, " ")
    .replace(/&amp;/g, "&");
}

export class PageError extends Error {}

/**
 * Fetches a page from one of the allowed hosts (host:port) and returns it
 * as text. JSON is returned as it is. Anything else is refused, so the
 * agent can't wander off the demo's shops.
 */
export async function readPage(url: string, allowedHosts: string[], fetchImpl: typeof fetch = fetch): Promise<string> {
  let u: URL;
  try {
    u = new URL(url);
  } catch {
    throw new PageError(`not a URL: ${url}`);
  }
  if (!/^https?:$/.test(u.protocol) || !allowedHosts.includes(u.host)) {
    throw new PageError(`this agent may only open pages on ${allowedHosts.join(", ")}`);
  }
  const resp = await fetchImpl(u, { signal: AbortSignal.timeout(10_000), headers: { "User-Agent": "piegen-demo-agent" } });
  if (!resp.ok) throw new PageError(`${url} answered HTTP ${resp.status}`);
  const body = (await resp.text()).slice(0, 200_000);
  const type = resp.headers.get("content-type") ?? "";
  const text = type.includes("json") ? body : htmlToText(body);
  return text.slice(0, 20_000); // what fits comfortably in a free model's context
}
