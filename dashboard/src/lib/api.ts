// A client for the gateway's user routes. Every request is signed with the
// user's key; the gateway checks the signature, not a cookie.
import { sign } from './signing.js';

/** A refusal from the gateway: its HTTP status and stable error code. */
export class ApiError extends Error {
	constructor(
		readonly status: number,
		readonly code: string,
		message: string
	) {
		super(message);
		this.name = 'ApiError';
	}
}

export interface Me {
	id: string;
	name: string;
}

export interface Approval {
	intent_id: string;
	agent_id: string;
	mandate_id: string;
	payee_vpa: string;
	purpose: string;
	amount_paise: number;
	risk_score: number;
	reasons: string[];
	status: string;
	step_up: boolean;
	created_at: string;
	expires_at: string;
}

export interface LedgerCheck {
	ok: boolean;
	rows: number;
	head_seq?: number;
	head_hash?: string;
	first_broken_seq?: number;
}

export class Client {
	readonly base: string;

	constructor(
		gateway: string,
		readonly userId: string,
		private readonly key: CryptoKey,
		private readonly doFetch: typeof fetch = (...a) => fetch(...a)
	) {
		this.base = gateway.replace(/\/+$/, '');
	}

	me(): Promise<Me> {
		return this.request<Me>('GET', '/v1/users/me');
	}

	async approvals(): Promise<Approval[]> {
		return (await this.request<{ approvals: Approval[] }>('GET', '/v1/approvals')).approvals ?? [];
	}

	verifyLedger(): Promise<LedgerCheck> {
		return this.request<LedgerCheck>('GET', '/v1/ledger/verify');
	}

	/** Opens the user's event stream (signed); lastId resumes after an event. */
	async stream(lastId: string, signal: AbortSignal, recent = 50): Promise<Response> {
		const path = lastId ? '/v1/stream' : `/v1/stream?recent=${recent}`;
		const headers: Record<string, string> = {
			...(await sign({ method: 'GET', requestURI: path, keyId: this.userId, key: this.key })),
			Accept: 'text/event-stream'
		};
		if (lastId) headers['Last-Event-ID'] = lastId;
		return this.doFetch(this.base + path, { headers, signal, cache: 'no-store' });
	}

	async request<T>(method: string, path: string, body?: unknown): Promise<T> {
		const raw = body === undefined ? undefined : new TextEncoder().encode(JSON.stringify(body));
		const headers: Record<string, string> = {
			...(await sign({ method, requestURI: path, keyId: this.userId, key: this.key, body: raw })),
			Accept: 'application/json'
		};
		if (raw) headers['Content-Type'] = 'application/json';
		let resp: Response;
		try {
			resp = await this.doFetch(this.base + path, { method, headers, body: raw as BodyInit | undefined });
		} catch {
			throw new ApiError(0, 'unreachable', `Can't reach the gateway at ${this.base}. Check the address and that it's running.`);
		}
		const text = await resp.text();
		let json: unknown = {};
		try {
			json = text ? JSON.parse(text) : {};
		} catch {
			throw new ApiError(resp.status, 'bad_response', `The gateway answered ${resp.status} with something that isn't JSON.`);
		}
		if (!resp.ok) {
			const e = json as { error?: string; message?: string };
			throw new ApiError(resp.status, e.error ?? `http_${resp.status}`, e.message ?? resp.statusText);
		}
		return json as T;
	}
}
