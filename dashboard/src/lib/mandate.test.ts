import { describe, expect, it } from 'vitest';
import { signingText, signMandate, type MandateTerms } from './mandate.js';
import { importSeed } from './signing.js';

// The same vector is pinned in gateway/internal/mandates (TestSigningBytesVectorMatchesTheDashboard).
const terms: MandateTerms = {
	id: 'man_weekly', version: 2, agent_id: 'agt_shopper', purpose: 'Milk & eggs <weekly> \u2028 ₹ "quoted"',
	total_cap_paise: 200000, per_txn_cap_paise: 80000, approval_threshold_paise: 50000,
	allowed_payees: ['Grocer@OKAXIS', 'dairy@ybl'], allowed_categories: ['pharmacy', 'groceries'],
	valid_from: new Date(1764720000 * 1000), valid_until: new Date(1765324800 * 1000 + 999)
};
const WANT = '{"kind":"piegen.mandate.v1","id":"man_weekly","version":2,"user":"usr_demo","agent":"agt_shopper","purpose":"Milk \\u0026 eggs \\u003cweekly\\u003e \\u2028 ₹ \\"quoted\\"","total_paise":200000,"per_txn_paise":80000,"approval_paise":50000,"payees":["dairy@ybl","grocer@okaxis"],"categories":["groceries","pharmacy"],"valid_from":1764720000,"valid_until":1765324800}';
const SIG = 'zDj3i52f/82IC42xEToTkAaQnAXUyw/OcWWiHormTqZRMVlj4Q3fOonnPiTucGEEyhlFrtqBwOjsR/jv+z+aAA==';

describe('mandate signing', () => {
	it('builds the same bytes as the gateway', () => {
		expect(signingText('usr_demo', terms)).toBe(WANT);
	});

	it('signs them, and sends whole-second times', async () => {
		const key = await importSeed(btoa(String.fromCharCode(...Array.from({ length: 32 }, (_, i) => i))));
		const body = await signMandate(key, 'usr_demo', terms);
		expect(body.signature).toBe(SIG);
		expect(body.valid_until).toBe('2025-12-10T00:00:00.000Z');
		expect(body.allowed_payees).toEqual(['Grocer@OKAXIS', 'dairy@ybl']);
	});

	it('writes no categories as an empty list', () => {
		expect(signingText('usr_demo', { ...terms, allowed_categories: [] })).toContain('"categories":[],');
	});
});
