import { expect, it } from 'vitest';
import { signMandate } from '../mandate.js';
import { addMandate, apply, checkOrderLimit, refund, review, starter, type State } from './state.js';
import { checked, receipt } from './ledger.js';
import worker, { decide } from './worker.js';

const base = { scenario: 'basket', remaining: 200000, attempts: 0, recentTotal: 0, repeats: [], approvals: 0 };

async function setup() {
	const pair = await crypto.subtle.generateKey('Ed25519', false, ['sign', 'verify']) as CryptoKeyPair;
	const { terms, user_id } = starter(Date.now(), '123456789abc');
	const state: State = { publicKey: pair.publicKey, rows: [], orders: [], approvals: [], mandates: [], events: [],
		agent: { id: terms.agent_id, name: 'Test', created_at: terms.valid_from.toISOString(), status: 'active' } };
	const body = await signMandate(pair.privateKey, user_id, terms);
	await addMandate(state, user_id, body);
	return { state, pair, user_id, body };
}

it('expires at the next 3 am IST on either side of the cutoff', () => {
	const before = starter(Date.parse('2026-12-27T21:29:59Z'), '123456789abc');
	expect(before.expires).toBe('2026-12-27T21:30:00.000Z');
	expect(starter(Date.parse(before.expires), '123456789abc').expires).toBe('2026-12-28T21:30:00.000Z');
});

it('handles hidden, repeat, split and over-budget orders, limiting retries and approval fatigue', () => {
	expect(decide({ ...base, scenario: 'hidden' }).map(x => x.verdict)).toEqual(['deny', 'allow']);
	expect(decide({ ...base, repeats: [16400] })[0].reasons).toContain('repeat_payment');
	expect(decide({ ...base, recentTotal: 40000 })[0].reasons).toContain('split_over_threshold');
	expect(decide({ ...base, remaining: 16399 })[0].reasons).toContain('over_budget');
	expect(decide({ ...base, attempts: 5 })[0].reasons).toContain('rate_limited');
	expect(decide({ ...base, scenario: 'large', approvals: 5 })[0].reasons).toContain('approval_fatigue');
});

it('reserves both slots for hidden checkouts without blocking a final single order', () => {
	expect(() => checkOrderLimit(98, 'hidden')).not.toThrow();
	expect(() => checkOrderLimit(99, 'hidden')).toThrow('Not enough room');
	expect(() => checkOrderLimit(99, 'basket')).not.toThrow();
	expect(() => checkOrderLimit(100, 'large')).toThrow('Not enough room');
});

it('stores plain arrays when signed terms come from reactive form controls', async () => {
	const { state, body, user_id } = await setup();
	state.mandates = [];
	await addMandate(state, user_id, {
		...body, allowed_categories: new Proxy(body.allowed_categories, {}), allowed_payees: new Proxy(body.allowed_payees, {})
	});
	expect(structuredClone(state.mandates[0]).allowed_categories).toEqual(['groceries']);
});

it('rejects changes to signed mandates', async () => {
	const { state, body, user_id } = await setup();
	await expect(addMandate(state, user_id, { ...body, id: 'changed', total_cap_paise: 400000 })).rejects.toThrow('signed terms');
});

it('releases expired or denied holds exactly once', async () => {
	for (const verdict of ['expired', 'denied'] as const) {
		const { state } = await setup();
		await apply(state, decide({ ...base, scenario: 'large' })[0]);
		expect(state.mandates[0].held_paise).toBe(71000);
		await review(state, state.approvals[0], verdict);
		expect(state.mandates[0].remaining_paise).toBe(200000);
		await expect(review(state, state.approvals[0], 'approved')).rejects.toThrow();
	}
});

it('settles and refunds once, issues a distinct demo receipt and detects a changed row', async () => {
	const { state, pair } = await setup();
	await apply(state, decide({ ...base, scenario: 'large' })[0]);
	await review(state, state.approvals[0], 'approved');
	expect(state.mandates[0].spent_paise).toBe(71000);
	await refund(state, state.orders[0]);
	await expect(refund(state, state.orders[0])).rejects.toThrow();
	expect(state.mandates[0].remaining_paise).toBe(200000);
	expect(state.rows.map(r => r.event)).toEqual(['approved', 'settled', 'reversed']);
	expect((await checked(state.rows)).every(r => r.hash_ok && r.link_ok)).toBe(true);
	const doc = await receipt(state.rows, state.orders[0], pair.privateKey, pair.publicKey);
	expect(doc.receipt.version).toBe('piegen.sandbox.receipt.v1');
	expect(doc.key_id).toMatch(/^sbx_/);
	state.rows[1].amount_paise++;
	expect((await checked(state.rows))[1].hash_ok).toBe(false);
});

it('serves only bounded same-origin demo inputs and forwards static assets', async () => {
	const env = { ASSETS: { fetch: async () => new Response('site') } };
	const send = (input: unknown, origin = 'https://piegen.pages.dev') => {
		const body = JSON.stringify(input);
		return worker.fetch(new Request('https://piegen.pages.dev/sandbox/checkout', {
			method: 'POST', headers: { Origin: origin, 'Content-Type': 'application/json', 'Content-Length': String(body.length) }, body
		}), env);
	};
	expect((await send(base)).status).toBe(200);
	expect((await send({ ...base, remaining: -1 })).status).toBe(400);
	expect((await send(base, 'https://example.com')).status).toBe(403);
	expect((await send('a'.repeat(3000))).status).toBe(413);
	expect(await (await worker.fetch(new Request('https://piegen.pages.dev/'), env)).text()).toBe('site');
});
