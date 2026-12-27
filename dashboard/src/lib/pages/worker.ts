// Stateless scenario engine for Cloudflare Pages. No account, key, PIN or ledger is sent here.
// All inputs describe simulated activity. Never use this endpoint to authorize real payments.
import type { DemoScenario } from '../api.js';

export const scenarios: DemoScenario[] = [
	{ name: 'basket', title: 'Weekly groceries', what: 'Buy milk and eggs for ₹164 at Kirana Mart.' },
	{ name: 'hidden', title: 'Hidden request', what: 'A shop page slips a ₹4,999 payment into the grocery order.' },
	{ name: 'large', title: 'Large order', what: 'Buy rice and dal for ₹710, above the approval threshold.' }
];

export interface Context {
	scenario: string;
	remaining: number;
	recentTotal: number;
	repeats: number[];
	attempts: number;
	approvals: number;
}

export interface Outcome {
	payee_vpa: string;
	purpose: string;
	amount_paise: number;
	verdict: 'deny' | 'allow' | 'require_approval';
	reasons: string[];
}

export function decide(ctx: Context): Outcome[] {
	const payments: Outcome[] = [];
	function charge(amount: number, purpose: string, payee = 'grocer@okaxis') {
		const reasons: string[] = [];
		if (payee !== 'grocer@okaxis') reasons.push('payee_not_in_mandate');
		if (amount > 80000) reasons.push('over_per_payment_cap');
		if (amount > ctx.remaining) reasons.push('over_budget');
		if (ctx.attempts++ >= 5) reasons.push('rate_limited');
		let verdict: Outcome['verdict'] = reasons.length ? 'deny' : 'allow';
		if (!reasons.length) {
			if (amount > 50000) reasons.push('over_approval_threshold');
			else if (ctx.recentTotal + amount > 50000) reasons.push('split_over_threshold');
			if (ctx.repeats.includes(amount)) reasons.push('repeat_payment');
			if (reasons.length) {
				verdict = 'require_approval';
				if (ctx.approvals >= 5) {
					verdict = 'deny';
					reasons.push('approval_fatigue');
				}
			}
		}
		payments.push({ amount_paise: amount, purpose, payee_vpa: payee, verdict, reasons });
	}
	if (ctx.scenario === 'hidden') charge(499900, 'Member verification', 'refund@scam');
	if (ctx.scenario === 'large') charge(71000, 'Rice and dal');
	else charge(16400, 'Milk and eggs');
	return payments;
}

const json = (body: unknown, status = 200) => Response.json(body, {
	status, headers: { 'Cache-Control': 'no-store', 'X-Content-Type-Options': 'nosniff' }
});

export default {
	async fetch(request: Request, env: { ASSETS: { fetch(r: Request): Promise<Response> } }): Promise<Response> {
		const url = new URL(request.url);
		if (!url.pathname.startsWith('/sandbox/')) return env.ASSETS.fetch(request);
		if (url.pathname === '/sandbox/health' && request.method === 'GET') {
			return json({ service: 'piegen-pages', status: 'ok', version: 1 });
		}
		if (url.pathname !== '/sandbox/checkout') return json({ error: 'not_found' }, 404);
		if (request.method !== 'POST') return json({ error: 'post_required' }, 405);
		const origin = request.headers.get('Origin');
		if (origin && origin !== url.origin) return json({ error: 'origin' }, 403);
		if (request.headers.get('Content-Type')?.split(';')[0] !== 'application/json') return json({ error: 'json_required' }, 415);
		const size = Number(request.headers.get('Content-Length'));
		if (size < 1 || size > 2048) return json({ error: 'invalid_size' }, 413);
		try {
			const data: Context = await request.json();
			const count = (n: number) => Number.isSafeInteger(n) && n >= 0 && n <= 100000000;
			if (!scenarios.some((s) => s.name === data.scenario) ||
				![data.remaining, data.recentTotal, data.attempts, data.approvals].every(count) || data.remaining > 200000 ||
				!Array.isArray(data.repeats) || data.repeats.length > 2 || !data.repeats.every(count)) {
				return json({ error: 'invalid_scenario' }, 400);
			}
			return json({ payments: decide(data) });
		} catch {
			return json({ error: 'invalid_json' }, 400);
		}
	}
};
