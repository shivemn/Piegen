import { expect, it } from 'vitest';
import { preview } from './simulation.js';

const limits = {
	allowed_payees: ['Grocer@okaxis'], allowed_categories: ['groceries'],
	total_cap_paise: 200000, per_txn_cap_paise: 80000, approval_threshold_paise: 50000
};
const check = (amount: number, spent = 0, payee = 'grocer@okaxis', category = '') =>
	preview(limits, payee, category, amount, spent);

it('uses inclusive caps and asks strictly above the threshold', () => {
	expect(check(500).result).toBe('Within limits');
	expect(check(500.01).result).toBe('Needs approval');
	expect(check(800, 1200).result).toBe('Needs approval');
	expect(check(800.01).result).toBe('Blocked');
	expect(check(500, 1500.01).result).toBe('Blocked');
});

it('matches either an explicit payee or a known shop type', () => {
	expect(check(164, 0, 'other@ybl').result).toBe('Blocked');
	expect(check(164, 0, 'other@ybl', 'groceries').result).toBe('Within limits');
	expect(check(164, 0, 'invalid', 'groceries').result).toBe('Check inputs');
	expect(check(4999, 0, 'other@ybl').why).toMatch(/payee.*limit.*remains/);
});

it('rejects blank, impossible or fractional paise inputs', () => {
	for (const bad of [NaN, Infinity, -1, 0, 1.009, 1e20]) expect(check(bad).result).toBe('Check inputs');
	for (const bad of [NaN, -1, 2000.01, 0.001]) expect(check(1, bad).result).toBe('Check inputs');
});
