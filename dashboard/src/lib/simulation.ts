import type { MandateTerms } from './mandate.js';
import { rupees } from './money.js';

export const vpa = /^[a-zA-Z0-9][a-zA-Z0-9._-]{1,255}@[a-zA-Z][a-zA-Z0-9]{1,63}$/;

export function validRupees(amount: number) {
	const paise = Math.round(amount * 100);
	return Number.isSafeInteger(paise) && paise / 100 === amount;
}

type Limits = Pick<MandateTerms, 'allowed_payees' | 'allowed_categories' | 'total_cap_paise' |
	'per_txn_cap_paise' | 'approval_threshold_paise'>;

export function preview(terms: Limits, payee: string, category: string, amount: number, spent: number) {
	const id = payee.trim().toLowerCase();
	if (!vpa.test(id)) return { result: 'Check inputs', why: 'Enter a UPI ID like grocer@okaxis.' };
	if (!validRupees(amount) || amount <= 0 || !validRupees(spent) || spent < 0) {
		return { result: 'Check inputs', why: 'Enter a positive purchase and zero or more spent, with up to two decimal places.' };
	}
	const paise = Math.round(amount * 100);
	const left = terms.total_cap_paise - Math.round(spent * 100);
	if (left < 0) return { result: 'Check inputs', why: 'Already spent exceeds the draft budget.' };
	const direct = terms.allowed_payees.some((p) => p.toLowerCase() === id);
	const reasons: string[] = [];
	if (!direct && !(category && terms.allowed_categories.includes(category))) reasons.push('Neither the payee nor the shop type is included.');
	if (paise > terms.per_txn_cap_paise) reasons.push('Above the ' + rupees(terms.per_txn_cap_paise) + ' payment limit.');
	if (paise > left) reasons.push('Only ' + rupees(left) + ' remains.');
	if (reasons.length) return { result: 'Blocked', why: reasons.join(' ') };
	const ask = paise > terms.approval_threshold_paise;
	return {
		result: ask ? 'Needs approval' : 'Within limits',
		why: (direct ? 'Payee matches. ' : 'Shop type matches. ') +
			(ask ? 'Above the ' + rupees(terms.approval_threshold_paise) + ' threshold. ' : '') +
			rupees(left - paise) + ' would remain.'
	};
}
