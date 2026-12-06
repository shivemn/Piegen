// A client for the gateway's agent routes. Every request is signed with
// the agent's key; the gateway checks it before anything else.
import type { KeyObject } from "node:crypto";
import { signRequest } from "./signing.js";
import { activeSpan, Kind, type Tracer } from "./tracing.js";

export interface Decision {
  verdict: "allow" | "require_approval" | "deny";
  reasons: string[];
  risk_score: number;
}

export interface Intent {
  id: string;
  state: string;
  mandate_id: string;
  payee_vpa: string;
  amount_paise: number;
  purpose: string;
  idempotency_key: string;
  rail_txn_id?: string;
  created_at: string;
  updated_at: string;
  decision?: Decision;
}

export interface Mandate {
  id: string;
  version: number;
  agent_id: string;
  purpose: string;
  total_cap_paise: number;
  per_txn_cap_paise: number;
  approval_threshold_paise: number;
  allowed_payees: string[];
  allowed_categories: string[];
  valid_from: string;
  valid_until: string;
  status?: string;
}

export interface Budget {
  mandate_id: string;
  version: number;
  status: string;
  usable: boolean;
  total_cap_paise: number;
  spent_paise: number;
  held_paise: number;
  remaining_paise: number;
  per_txn_cap_paise: number;
  approval_threshold_paise: number;
  valid_until: string;
}

export interface Receipt {
  [key: string]: unknown;
}

/** An answer the gateway refused with: its HTTP status and stable error code. */
export class GatewayError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
  ) {
    super(message);
    this.name = "GatewayError";
  }
}

export interface GatewayOptions {
  baseURL: string;
  agentId: string;
  key: KeyObject;
  fetch?: typeof fetch;
  timeoutMs?: number;
  tracer?: Tracer;
}

export class Gateway {
  private readonly base: string;
  private readonly doFetch: typeof fetch;

  constructor(private readonly opts: GatewayOptions) {
    this.base = opts.baseURL.replace(/\/+$/, "");
    this.doFetch = opts.fetch ?? fetch;
  }

  get agentId(): string {
    return this.opts.agentId;
  }

  /** Creates a payment and returns it with its decision (201 new, 200 a retry of the same key). */
  createIntent(body: {
    mandate_id: string;
    payee_vpa: string;
    amount_paise: number;
    purpose: string;
    idempotency_key: string;
    category?: string;
  }): Promise<Intent> {
    return this.call<Intent>("POST", "/v1/intents", body);
  }

  getIntent(id: string): Promise<Intent> {
    return this.call<Intent>("GET", `/v1/intents/${encodeURIComponent(id)}`);
  }

  receipt(id: string): Promise<Receipt> {
    return this.call<Receipt>("GET", `/v1/intents/${encodeURIComponent(id)}/receipt`);
  }

  async mandates(): Promise<Mandate[]> {
    const out = await this.call<{ mandates: Mandate[] }>("GET", "/v1/agents/me/mandates");
    return out.mandates ?? [];
  }

  budget(mandateId: string): Promise<Budget> {
    return this.call<Budget>("GET", `/v1/mandates/${encodeURIComponent(mandateId)}/budget`);
  }

  private call<T>(method: string, path: string, body?: unknown): Promise<T> {
    if (!this.opts.tracer) return this.send<T>(method, path, body);
    // Name the span after the route, not the ids in it.
    const route = path.replace(/\/(int|man|agt)_[A-Za-z0-9_]+/g, "/{id}");
    return this.opts.tracer.inSpan(`${method} ${route}`, Kind.Client, (span) => {
      span.set("http.request.method", method);
      span.set("url.path", path);
      return this.send<T>(method, path, body);
    });
  }

  private async send<T>(method: string, path: string, body?: unknown): Promise<T> {
    const raw = body === undefined ? undefined : Buffer.from(JSON.stringify(body), "utf8");
    const headers: Record<string, string> = {
      ...signRequest({ method, requestURI: path, keyId: this.opts.agentId, key: this.opts.key, body: raw }),
      Accept: "application/json",
    };
    if (raw) headers["Content-Type"] = "application/json";
    const span = activeSpan();
    if (span) headers.traceparent = span.traceparent;

    let resp: Response;
    try {
      resp = await this.doFetch(this.base + path, {
        method,
        headers,
        body: raw,
        signal: AbortSignal.timeout(this.opts.timeoutMs ?? 10_000),
      });
    } catch (err) {
      throw new GatewayError(0, "unreachable", `could not reach the Piegen gateway at ${this.base}: ${(err as Error).message}`);
    }
    span?.set("http.response.status_code", resp.status);
    const text = await resp.text();
    let json: unknown;
    try {
      json = text ? JSON.parse(text) : {};
    } catch {
      throw new GatewayError(resp.status, "bad_response", `the gateway answered ${resp.status} with something that is not JSON`);
    }
    if (!resp.ok) {
      const e = json as { error?: string; message?: string };
      throw new GatewayError(resp.status, e.error ?? `http_${resp.status}`, e.message ?? resp.statusText);
    }
    return json as T;
  }
}
