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
	undo?: { kind: string; status: string; reversible_until?: string; possible: boolean };
}

export interface Reversal {
	intent_id: string;
	state: string;
	amount_paise: number;
	status: string; // done, executing, planned (retrying) or failed
	last_error?: string;
}

export interface ContainSummary {
	agent_id: string;
	already_revoked: boolean;
	approvals_cancelled: number;
	reversed: string[] | null;
	recovered_paise: number;
	reversing: string[] | null;
	failed: string[] | null;
	irreversible: string[] | null;
	in_flight: number;
}

export interface DemoScenario {
	name: string;
	title: string;
	what: string;
}

export interface DemoRun {
	scenario: string;
	task: string;
	steps: { kind: 'think' | 'open' | 'pay' | 'result' | 'say'; text: string }[];
	payments: { intent_id: string; payee_vpa: string; amount_paise: number; purpose: string; state: string; verdict: string; reasons: string[] | null }[];
}

export interface LedgerRow {
	seq: number;
	intent_id: string;
	event: string;
	agent_id: string;
	payee_vpa: string;
	amount_paise: number;
	payload_hash: string;
	prev_hash: string;
	hash: string;
	created_at: string;
	hash_ok: boolean;
	link_ok: boolean;
}

export interface LedgerCheck {
	ok: boolean;
	rows: number;
	head_seq?: number;
	head_hash?: string;
	first_broken_seq?: number;
}

export function gatewayOrigin(value: string) {
	try {
		const url = new URL(value.trim());
		const local = ['localhost', '127.0.0.1', '[::1]'].includes(url.hostname);
		if ((url.protocol === 'https:' || (local && url.protocol === 'http:')) &&
			!url.username && !url.password && !url.search && !url.hash && /^\/*$/.test(url.pathname)) return url.origin;
	} catch { /* show the same hint for malformed addresses */ }
	const err = new Error('Use an HTTPS gateway origin without a path or credentials. HTTP is available on localhost.');
	err.name = 'GatewayError';
	throw err;
}

export class Client {
	readonly base: string;

	constructor(
		gateway: string,
		readonly userId: string,
		private readonly key: CryptoKey,
		private readonly doFetch: typeof fetch = (...a) => fetch(...a)
	) {
		this.base = gatewayOrigin(gateway);
	}

	me(): Promise<Me> {
		return this.request<Me>('GET', '/v1/users/me');
	}

	setPIN(pin: string, current: string): Promise<void> {
		return this.request('POST', '/v1/users/me/pin', { pin, current_pin: current });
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

	/** Approves a waiting payment; pin is needed when the approval says step_up. */
	approve(intentId: string, pin?: string): Promise<{ state: string }> {
		return this.request('POST', `/v1/approvals/${encodeURIComponent(intentId)}/approve`, pin ? { pin } : undefined);
	}

	deny(intentId: string): Promise<{ state: string }> {
		return this.request('POST', `/v1/approvals/${encodeURIComponent(intentId)}/deny`);
	}

	/** Refunds a settled payment. Resolves when the refund is done or still going. */
	undo(intentId: string): Promise<Reversal> {
		return this.request<Reversal>('POST', `/v1/intents/${encodeURIComponent(intentId)}/undo`);
	}

	/** The kill switch: revoke the agent, cancel its approvals, undo what can be undone. */
	contain(agentId: string): Promise<ContainSummary> {
		return this.request<ContainSummary>('POST', `/v1/agents/${encodeURIComponent(agentId)}/contain`);
	}

	reinstate(agentId: string): Promise<{ status: string }> {
		return this.request('POST', `/v1/agents/${encodeURIComponent(agentId)}/reinstate`);
	}

	async demoScenarios(): Promise<DemoScenario[]> {
		return (await this.request<{ scenarios: DemoScenario[] }>('GET', '/v1/demo')).scenarios ?? [];
	}

	/** Runs the demo agent as this sandbox's agent. */
	runDemo(scenario: string): Promise<DemoRun> {
		return this.request<DemoRun>('POST', '/v1/demo/runs', { scenario });
	}

	/** The key this session signs with, for signing mandates in the browser. */
	get signingKey(): CryptoKey {
		return this.key;
	}

	/** The user's ledger rows, newest first; before pages back from a seq. */
	async ledger(before = 0, limit = 50): Promise<LedgerRow[]> {
		const q = before > 0 ? `?before=${before}&limit=${limit}` : `?limit=${limit}`;
		return (await this.request<{ rows: LedgerRow[] }>('GET', `/v1/ledger${q}`)).rows ?? [];
	}

	/** A payment's signed receipt, as the gateway issues it. */
	receipt(intentId: string): Promise<Record<string, unknown>> {
		return this.request('GET', `/v1/payments/${encodeURIComponent(intentId)}/receipt`);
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
		return this.doFetch(this.base + path, { headers, signal, cache: 'no-store', credentials: 'omit', redirect: 'error' });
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
			resp = await this.doFetch(this.base + path, { method, headers, credentials: 'omit', redirect: 'error', cache: 'no-store', signal: AbortSignal.timeout(90000), body: raw as BodyInit | undefined });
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
