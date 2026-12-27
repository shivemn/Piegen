// The live feed: every decision on the user's payments, newest first, kept
// up to date as payments settle, wait for approval, or are undone.
import type { Client } from './api.js';
import { follow, type Status, type StreamEvent } from './sse.js';

interface Step {
	id: string;
	label: string;
}

const decisionLabel: Record<string, string> = {
	allow: 'Gateway allowed the payment', deny: 'Gateway blocked the payment',
	require_approval: 'Gateway requested approval'
};

const eventLabel: Record<string, string> = {
	'piegen.approval.approved': 'Approval granted',
	'piegen.approval.denied': 'Approval denied',
	'piegen.approval.expired': 'Approval expired',
	'piegen.intent.submitted': 'Payment submitted',
	'piegen.intent.pending_check': 'Confirmation pending',
	'piegen.intent.settled': 'Payment settled',
	'piegen.intent.failed': 'Payment failed',
	'piegen.intent.expired': 'Payment expired',
	'piegen.reversal.started': 'Refund requested',
	'piegen.intent.reversed': 'Payment refunded',
	'piegen.reversal.failed': 'Refund failed'
};

export interface Row {
	steps: Step[];
	id: string;
	agent: string;
	payee: string;
	purpose: string;
	paise: number;
	verdict: string;
	reasons: string[];
	risk: number;
	decidedAt?: number; // ms since epoch (events from older gateways lack it)
	latencyMs?: number; // how long the gateway took to decide
	shownAfterMs?: number; // decision to screen, for decisions that arrived live
	state: string;
	fresh: boolean;
}

export interface Notice {
	id: string;
	at: number;
	text: string;
}

const MAX = 200;

class Feed {
	rows = $state<Row[]>([]);
	notices = $state<Notice[]>([]);
	status = $state<Status>('stopped');
	private abort: AbortController | null = null;

	start(client: Client) {
		this.stop();
		this.rows = [];
		this.notices = [];
		const ac = new AbortController();
		this.abort = ac;
		void follow(
			(last, signal) => client.stream(last, signal),
			(e) => { if (!ac.signal.aborted) this.apply(e); },
			(s) => { if (!ac.signal.aborted) this.status = s; },
			ac.signal
		);
	}

	stop() {
		this.abort?.abort();
		this.abort = null;
		this.rows = [];
		this.notices = [];
		this.status = 'stopped';
	}

	/** Pending approvals in the feed, for the nav. */
	get waiting() {
		return this.rows.filter((r) => r.state === 'pending_approval').length;
	}

	apply(e: StreamEvent) {
		let p: Record<string, any>;
		try {
			p = JSON.parse(e.data);
		} catch {
			return;
		}
		if (!p || typeof p !== 'object') return;
		const now = Date.now();
		if (e.event === 'piegen.intent.decided') {
			// Replaying a decision must not overwrite later settlement or refund events.
			if (!p.intent_id || this.rows.some((r) => r.id === p.intent_id)) return;
			const decidedAt = Date.parse(p.decided_at);
			const lag = Number.isNaN(decidedAt) ? Infinity : now - decidedAt;
			const live = lag >= -1000 && lag < 5000; // arrived as it happened, not replayed history
			const row: Row = {
				steps: [{ id: e.id, label: decisionLabel[p.verdict] ?? 'Gateway decision' }],
				id: p.intent_id, agent: p.agent_id, payee: p.payee_vpa ?? '', purpose: p.purpose ?? '', paise: p.amount_paise,
				verdict: p.verdict, reasons: p.reasons ?? [], risk: p.risk_score ?? 0,
				decidedAt: Number.isNaN(decidedAt) ? undefined : decidedAt,
				latencyMs: typeof p.latency_ms === 'number' ? p.latency_ms : undefined,
				shownAfterMs: live ? Math.max(0, lag) : undefined, state: p.state ?? '', fresh: live
			};
			this.rows = [row, ...this.rows].slice(0, MAX);
			return;
		}
		const state = stateOf(e.event, p);
		const label = eventLabel[e.event];
		if (label && p.intent_id) {
			const row = this.rows.find((r) => r.id === p.intent_id);
			if (row) {
				if (e.id && row.steps.some((step) => step.id === e.id)) return;
				row.steps.push({ id: e.id, label });
				if (state) row.state = state;
				row.fresh = false;
			}
		}
		const text = noticeOf(e.event, p);
		if (text) this.notices = [{ id: e.id, at: now, text }, ...this.notices].slice(0, 20);
	}
}

function stateOf(event: string, p: Record<string, any>): string | null {
	if (event.startsWith('piegen.approval.')) {
		const s = event.slice('piegen.approval.'.length);
		return s === 'approved' ? 'authorised' : s === 'denied' ? 'denied' : s === 'expired' ? 'expired' : null;
	}
	if (event === 'piegen.intent.reversed') return 'reversed';
	if (event.startsWith('piegen.intent.') && event !== 'piegen.intent.received' && event !== 'piegen.intent.decided') {
		return p.state ?? event.slice('piegen.intent.'.length);
	}
	return null;
}

function noticeOf(event: string, p: Record<string, any>): string | null {
	switch (event) {
		case 'piegen.agent.suspended':
			return `${p.agent_id} was suspended: it asked for approval too often.`;
		case 'piegen.agent.revoked':
			return `${p.agent_id} was revoked.`;
		case 'piegen.agent.reinstated':
			return `${p.agent_id} was reinstated.`;
		case 'piegen.agent.contained':
			return `Kill switch on ${p.agent_id}: ${p.reversed?.length ?? 0} payments refunded.`;
		case 'piegen.reversal.failed':
			return `A refund failed for ${p.intent_id}; it needs you.`;
	}
	return null;
}

export const feed = new Feed();
