import { expect, it } from 'vitest';
import { starterTerms } from './sandbox.js';

const now = Date.parse('2026-12-03T04:00:00Z');
const sb = {
	user_id: 'usr_sbx_123456abcdef', agent_id: 'agt_sbx_123456abcdef', expires: '2026-12-03T21:30:00Z',
	mandate: {
		id: 'man_sbx_123456abcdef', agent_id: 'agt_sbx_123456abcdef', purpose: 'Weekly groceries', version: 1,
		total_cap_paise: 200000, per_txn_cap_paise: 80000, approval_threshold_paise: 50000,
		allowed_payees: ['dairy@ybl', 'grocer@okaxis'], allowed_categories: ['groceries'],
		valid_from: '2026-12-03T03:59:00Z', valid_until: '2026-12-10T04:00:00Z'
	}
};
it('accepts the starter contract only for this sandbox', () => {
	expect(starterTerms(sb, now).valid_until.toISOString()).toBe('2026-12-10T04:00:00.000Z');
	for (const patch of [{ total_cap_paise: 200001 }, { per_txn_cap_paise: 99999 }, { approval_threshold_paise: 0 },
		{ agent_id: 'other' }, { allowed_payees: ['other@ybl'] }, { allowed_categories: ['other'] },
		{ valid_until: '2028-01-01' }, { valid_from: 'invalid' }]) {
		expect(() => starterTerms({ ...sb, mandate: { ...sb.mandate, ...patch } }, now)).toThrow(/No mandate/);
	}
});
