import { describe, expect, it } from 'vitest';

// The feed module uses Svelte runes; test its event handling through a tiny
// stand-in for $state.
(globalThis as any).$state = <T>(v: T) => v;
const { feed } = await import('./feed.svelte.js');

const decided = (over: Record<string, unknown> = {}) => ({
	id: '1',
	event: 'piegen.intent.decided',
	data: JSON.stringify({
		intent_id: 'int_1', agent_id: 'agt_a', payee_vpa: 'grocer@okaxis', purpose: 'milk', amount_paise: 16400,
		verdict: 'allow', reasons: [], state: 'authorised', decided_at: new Date().toISOString(), latency_ms: 12.5, ...over
	})
});

describe('feed', () => {
	it('adds decisions newest first and follows their state', () => {
		feed.rows = [];
		feed.apply(decided());
		feed.apply({ ...decided({ intent_id: 'int_2', verdict: 'deny', reasons: ['payee_not_in_mandate'], state: 'denied' }), id: '2' });
		expect(feed.rows.map((r) => r.id)).toEqual(['int_2', 'int_1']);
		expect(feed.rows[1]!.shownAfterMs).toBeLessThan(1000);
		feed.apply({ id: '3', event: 'piegen.intent.settled', data: JSON.stringify({ intent_id: 'int_1', state: 'settled' }) });
		expect(feed.rows.find((r) => r.id === 'int_1')!.state).toBe('settled');
		feed.apply({ id: '4', event: 'piegen.intent.reversed', data: JSON.stringify({ intent_id: 'int_1' }) });
		expect(feed.rows.find((r) => r.id === 'int_1')!.state).toBe('reversed');
	});

	it("doesn't invent timings for events that lack them", () => {
		feed.rows = [];
		feed.apply(decided({ decided_at: undefined, latency_ms: undefined }));
		const r = feed.rows[0]!;
		expect(r.decidedAt).toBeUndefined();
		expect(r.latencyMs).toBeUndefined();
		expect(r.shownAfterMs).toBeUndefined();
		expect(r.fresh).toBe(false);
	});

	it('turns agent events into notices and counts waiting approvals', () => {
		feed.rows = [];
		feed.notices = [];
		feed.apply(decided({ state: 'pending_approval', verdict: 'require_approval' }));
		expect(feed.waiting).toBe(1);
		feed.apply({ id: '9', event: 'piegen.agent.suspended', data: JSON.stringify({ agent_id: 'agt_a' }) });
		expect(feed.notices[0]!.text).toMatch(/agt_a was suspended/);
		feed.apply({ id: '10', event: 'piegen.approval.approved', data: JSON.stringify({ intent_id: 'int_1' }) });
		expect(feed.waiting).toBe(0);
	});
});
