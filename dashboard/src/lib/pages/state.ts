import type { Agent, Approval, DemoRun, LedgerRow, Mandate, Payment } from '../api.js';
import { signingText, type signMandate } from '../mandate.js';
import { starterTerms } from '../sandbox.js';
import type { StreamEvent } from '../sse.js';
import { append } from './ledger.js';
import type { Outcome } from './worker.js';

export interface State {
	agent: Agent;
	mandates: Mandate[];
	orders: Payment[];
	approvals: Approval[];
	rows: LedgerRow[];
	events: StreamEvent[];
	publicKey: CryptoKey;
	pin?: { salt: Uint8Array<ArrayBuffer>; hash: string };
}

const iso = (n: number) => new Date(n).toISOString();
export const now = () => new Date().toISOString();
export const id = () => crypto.randomUUID().replaceAll('-', '').slice(0, 12);
export const ttl = 600000;

export function checkOrderLimit(used: number, scenario: string) {
	// A hidden checkout records both the blocked request and the grocery order.
	const needed = scenario === 'hidden' ? 2 : 1;
	if (used + needed > 100) {
		throw new Error('Not enough room for this checkout. Sign out to start a new sandbox.');
	}
}

export function starter(time: number, suffix: string) {
	// 03:00 India time is 21:30 UTC on the previous calendar day.
	const tomorrow = Math.floor((time + 9000000) / 86400000 + 1) * 86400000 - 9000000;
	const user_id = 'usr_sbx_' + suffix;
	const agent_id = 'agt_sbx_' + suffix;
	const expires = iso(tomorrow);
	const mandate = {
		id: 'man_sbx_' + suffix, agent_id, version: 1, purpose: 'Weekly groceries',
		total_cap_paise: 200000, per_txn_cap_paise: 80000, approval_threshold_paise: 50000,
		allowed_payees: ['dairy@ybl', 'grocer@okaxis'], allowed_categories: ['groceries'],
		valid_from: iso(time), valid_until: iso(time + 7 * 86400000)
	};
	return { expires, user_id, terms: starterTerms({ user_id, agent_id, expires, mandate }, time) };
}

export async function addMandate(s: State, user: string, m: Awaited<ReturnType<typeof signMandate>>) {
	if (s.agent.status !== 'active' || m.agent_id !== s.agent.id || s.mandates.some(x => x.id === m.id) ||
		s.mandates.length >= 50 || m.version !== 1 || !(Date.parse(m.valid_until) > Date.now())) {
		throw new Error('Cannot add this mandate. Check the agent, dates and sandbox limits.');
	}
	const text = signingText(user, { ...m, valid_from: new Date(m.valid_from), valid_until: new Date(m.valid_until) });
	const valid = await crypto.subtle.verify('Ed25519', s.publicKey, Uint8Array.from(atob(m.signature), c => c.charCodeAt(0)), new TextEncoder().encode(text));
	if (!valid) throw new Error('The signed terms do not match.');
	// Svelte form arrays may be reactive proxies. IndexedDB needs a plain snapshot.
	const item = { ...m, allowed_categories: [...m.allowed_categories], allowed_payees: [...m.allowed_payees], status: 'active', usable: true, held_paise: 0, spent_paise: 0, remaining_paise: m.total_cap_paise };
	s.mandates.push(item);
	return item;
}

export function emit(s: State, event: string, data: object) {
	s.events.push({ id: String(s.events.length + 1), event: 'piegen.' + event, data: JSON.stringify({ agent_id: s.agent.id, ...data }) });
}

function budget(m: Mandate, held: number, spent: number) {
	m.held_paise += held;
	m.spent_paise += spent;
	m.remaining_paise = m.total_cap_paise - m.spent_paise - m.held_paise;
	if (Math.min(m.held_paise, m.spent_paise, m.remaining_paise) < 0) throw new Error('Invalid budget transition.');
}

async function settle(s: State, p: Payment) {
	budget(s.mandates[0], 0, p.amount_paise);
	p.state = 'settled';
	p.undo = { kind: 'refund', possible: true, status: 'available' };
	await append(s.rows, s.agent.id, p, 'settled');
	emit(s, 'intent.settled', { intent_id: p.id });
}

export async function apply(s: State, item: Outcome): Promise<DemoRun['payments'][number]> {
	const m = s.mandates[0];
	const created_at = now();
	const { verdict, reasons, payee_vpa, purpose, amount_paise } = item;
	const state = verdict === 'deny' ? 'denied' : verdict === 'allow' ? 'authorised' : 'pending_approval';
	const p: Payment = { id: 'int_' + id(), state, mandate_id: m.id, created_at, updated_at: created_at, payee_vpa, purpose, amount_paise };
	s.orders.push(p);
	const intent_id = p.id;
	emit(s, 'intent.decided', { ...item, intent_id, decided_at: created_at, state });
	if (state === 'authorised') await settle(s, p);
	else if (state === 'pending_approval') {
		budget(m, amount_paise, 0);
		s.approvals.push({
			intent_id, agent_id: s.agent.id, mandate_id: m.id, payee_vpa, purpose, amount_paise, reasons, risk_score: 0,
			status: 'pending', step_up: !!s.pin && amount_paise > 50000, created_at, expires_at: iso(Date.now() + ttl)
		});
	} else {
		await append(s.rows, s.agent.id, p, 'denied');
		if (reasons.includes('approval_fatigue')) {
			s.agent.status = 'suspended';
			emit(s, 'agent.suspended', {});
		}
	}
	return { ...item, intent_id, state: p.state };
}

export async function review(s: State, a: Approval, decision: 'approved' | 'denied' | 'expired') {
	if (a.status !== 'pending') throw new Error('This payment has already been reviewed.');
	const p = s.orders.find(x => x.id === a.intent_id)!;
	if (decision === 'approved' && (!s.mandates[0].usable || s.agent.status !== 'active' || Date.parse(a.expires_at) <= Date.now())) {
		throw new Error('This payment is no longer eligible for approval.');
	}
	a.status = decision;
	p.updated_at = now();
	budget(s.mandates[0], -a.amount_paise, 0);
	emit(s, 'approval.' + decision, { intent_id: p.id });
	await append(s.rows, s.agent.id, p, decision);
	if (decision === 'approved') await settle(s, p);
	else p.state = decision;
	return { state: p.state };
}

export async function refund(s: State, p: Payment) {
	if (!p.undo?.possible || p.state !== 'settled') throw new Error('Only settled payments can be refunded once.');
	emit(s, 'reversal.started', { intent_id: p.id });
	p.state = 'reversed';
	p.updated_at = now();
	p.undo = { ...p.undo, possible: false, status: 'done' };
	budget(s.mandates[0], 0, -p.amount_paise);
	await append(s.rows, s.agent.id, p, 'reversed');
	emit(s, 'intent.reversed', { intent_id: p.id });
	return { intent_id: p.id, state: p.state, amount_paise: p.amount_paise, status: 'done' };
}
