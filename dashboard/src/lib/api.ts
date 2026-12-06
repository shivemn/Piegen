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
	status: string;
	usable: boolean;
	spent_paise: number;
	held_paise: number;
	remaining_paise: number;
}

export interface Agent {
	id: string;
	name: string;
	status: string;
	created_at: string;
}

export interface Payment {
	id: string;
	state: string;
	mandate_id: string;
	payee_vpa: string;
	amount_paise: number;
	purpose: string;
	created_at: string;
	updated_at: string;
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

	async mandates(): Promise<Mandate[]> {
		return (await this.request<{ mandates: Mandate[] }>('GET', '/v1/mandates')).mandates ?? [];
	}

	async agents(): Promise<Agent[]> {
		return (await this.request<{ agents: Agent[] }>('GET', '/v1/agents')).agents ?? [];
	}

	async payments(mandateId: string): Promise<Payment[]> {
		return (await this.request<{ payments: Payment[] }>('GET', `/v1/mandates/${encodeURIComponent(mandateId)}/payments`)).payments ?? [];
	}

	/** Creates a mandate (version 1) or its next version, from a signed body. */
	saveMandate(body: { id: string; version: number }): Promise<Mandate> {
		const path = body.version === 1 ? '/v1/mandates' : `/v1/mandates/${encodeURIComponent(body.id)}/versions`;
		return this.request<Mandate>('POST', path, body);
	}

	revokeMandate(id: string): Promise<Mandate> {
		return this.request<Mandate>('POST', `/v1/mandates/${encodeURIComponent(id)}/revoke`);
	}

	/** The key this session signs with, for signing mandates in the browser. */
	get signingKey(): CryptoKey {
		return this.key;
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
