// Tracing for the MCP server, in OpenTelemetry's wire formats without the
// SDK (see docs/adr/0010-tracing-without-the-sdk.md): each tool call starts
// a trace, the traceparent header carries it to the gateway, and finished
// spans go to an OTLP/HTTP receiver as OTLP JSON.
//
//	OTEL_EXPORTER_OTLP_TRACES_ENDPOINT  full URL, or
//	OTEL_EXPORTER_OTLP_ENDPOINT         base URL (/v1/traces is added)
//	OTEL_SERVICE_NAME                   default piegen-mcp
import { AsyncLocalStorage } from "node:async_hooks";
import { randomBytes } from "node:crypto";

export enum Kind {
  Internal = 1,
  Server = 2,
  Client = 3,
}

type Value = string | number | boolean;

export class Span {
  readonly traceId: string;
  readonly spanId: string;
  readonly parentId?: string;
  private readonly start = nowNanos();
  private end?: bigint;
  private readonly attrs: [string, Value][] = [];
  private status?: { code: number; message?: string };

  constructor(
    private readonly tracer: Tracer,
    readonly name: string,
    readonly kind: Kind,
    parent?: Span,
  ) {
    this.traceId = parent?.traceId ?? hex(16);
    this.parentId = parent?.spanId;
    this.spanId = hex(8);
  }

  get traceparent(): string {
    return `00-${this.traceId}-${this.spanId}-01`;
  }

  set(key: string, value: Value | undefined): void {
    if (value !== undefined) this.attrs.push([key, value]);
  }

  fail(message: string): void {
    this.status = { code: 2, message };
  }

  finish(): void {
    if (this.end !== undefined) return;
    this.end = nowNanos();
    this.tracer.finished(this);
  }

  /** The span as OTLP JSON. */
  toOTLP(): Record<string, unknown> {
    return {
      traceId: this.traceId,
      spanId: this.spanId,
      ...(this.parentId ? { parentSpanId: this.parentId } : {}),
      name: this.name,
      kind: this.kind,
      startTimeUnixNano: this.start.toString(),
      endTimeUnixNano: (this.end ?? nowNanos()).toString(),
      attributes: this.attrs.map(([key, v]) => ({ key, value: otlpValue(v) })),
      ...(this.status ? { status: this.status } : {}),
    };
  }
}

const active = new AsyncLocalStorage<Span>();

/** The span the current async context runs in, if any. */
export function activeSpan(): Span | undefined {
  return active.getStore();
}

export interface TracerOptions {
  fetch?: typeof fetch;
}

export class Tracer {
  private queue: Span[] = [];
  private sending: Promise<void> = Promise.resolve();

  constructor(
    readonly service: string,
    private readonly url?: string,
    private readonly opts: TracerOptions = {},
  ) {}

  static fromEnv(
    service = "piegen-mcp",
    env: NodeJS.ProcessEnv = process.env,
    opts: TracerOptions = {},
  ): Tracer {
    const base = env.OTEL_EXPORTER_OTLP_ENDPOINT?.replace(/\/+$/, "");
    const url =
      env.OTEL_EXPORTER_OTLP_TRACES_ENDPOINT ||
      (base ? `${base}/v1/traces` : undefined);
    return new Tracer(env.OTEL_SERVICE_NAME || service, url, opts);
  }

  get exporting(): boolean {
    return !!this.url;
  }

  /** Runs fn in a new span (a child of the active one), ending it when fn settles. */
  async inSpan<T>(
    name: string,
    kind: Kind,
    fn: (span: Span) => Promise<T>,
  ): Promise<T> {
    const span = new Span(this, name, kind, activeSpan());
    try {
      return await active.run(span, () => fn(span));
    } catch (err) {
      span.fail((err as Error).message);
      throw err;
    } finally {
      span.finish();
    }
  }

  /** Called by Span.finish. A finished root span sends its whole trace. */
  finished(span: Span): void {
    if (!this.url) return;
    this.queue.push(span);
    if (!span.parentId || this.queue.length >= 256) void this.flush();
  }

  /** Sends what's queued; never throws, since tracing must not break a payment. */
  flush(): Promise<void> {
    const batch = this.queue.splice(0);
    if (!batch.length || !this.url) return this.sending;
    const body = JSON.stringify({
      resourceSpans: [
        {
          resource: {
            attributes: [
              { key: "service.name", value: { stringValue: this.service } },
            ],
          },
          scopeSpans: [
            { scope: { name: "piegen" }, spans: batch.map((s) => s.toOTLP()) },
          ],
        },
      ],
    });
    const doFetch = this.opts.fetch ?? fetch;
    this.sending = this.sending.then(async () => {
      try {
        const resp = await doFetch(this.url!, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body,
          signal: AbortSignal.timeout(5_000),
        });
        if (!resp.ok)
          console.error(`piegen-mcp: trace export answered ${resp.status}`);
      } catch (err) {
        console.error(
          `piegen-mcp: trace export failed: ${(err as Error).message}`,
        );
      }
    });
    return this.sending;
  }
}

function otlpValue(v: Value): Record<string, unknown> {
  if (typeof v === "boolean") return { boolValue: v };
  if (typeof v === "number")
    return Number.isInteger(v) ? { intValue: String(v) } : { doubleValue: v };
  return { stringValue: v };
}

function hex(bytes: number): string {
  for (;;) {
    const h = randomBytes(bytes).toString("hex");
    if (/[^0]/.test(h)) return h;
  }
}

// Wall-clock nanoseconds that never run backwards within this process.
const epoch = BigInt(Date.now()) * 1_000_000n - process.hrtime.bigint();
function nowNanos(): bigint {
  return epoch + process.hrtime.bigint();
}
