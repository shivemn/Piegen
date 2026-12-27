import type { MandateTerms } from './mandate.js';

type Starter = Omit<MandateTerms, 'valid_from' | 'valid_until'> & { valid_from: string; valid_until: string };
export interface Sandbox {
	user_id: string;
	agent_id: string;
	mandate: Starter;
	expires: string;
}

// Never sign broader terms than those offered on the demo screen.
export function starterTerms(sb: Sandbox, now = Date.now()): MandateTerms {
	const fail = new Error('The sandbox terms changed. No mandate was signed. Reload and try again.');
	fail.name = 'MandateError';
	const suffix = /^usr_sbx_([a-f0-9]{12})$/.exec(sb?.user_id)?.[1];
	const m = sb?.mandate;
	if (!suffix || !m || sb.agent_id !== 'agt_sbx_' + suffix || m.agent_id !== sb.agent_id ||
		m.id !== 'man_sbx_' + suffix || m.version !== 1 || m.purpose !== 'Weekly groceries' ||
		m.total_cap_paise !== 200000 || m.per_txn_cap_paise !== 80000 || m.approval_threshold_paise !== 50000 ||
		!Array.isArray(m.allowed_payees) || m.allowed_payees.length !== 2 ||
		!m.allowed_payees.includes('dairy@ybl') || !m.allowed_payees.includes('grocer@okaxis') ||
		!Array.isArray(m.allowed_categories) || m.allowed_categories.length !== 1 || m.allowed_categories[0] !== 'groceries') throw fail;
	const from = Date.parse(m.valid_from), until = Date.parse(m.valid_until), expires = Date.parse(sb.expires);
	if (![from, until, expires].every(Number.isFinite) || Math.abs(from - now) > 6 * 60000 ||
		until <= Math.max(now, from) || until - from > 7 * 86400000 + 60000 ||
		expires <= now || expires > now + 86400000 + 300000) throw fail;
	return { ...m, valid_from: new Date(from), valid_until: new Date(until) };
}
