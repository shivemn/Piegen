import { expect, it } from 'vitest';
import { rupees } from './money.js';

it('formats Indian rupees with Indian grouping', () => {
	expect(rupees(16400)).toBe('₹164');
	expect(rupees(499900)).toBe('₹4,999');
	expect(rupees(123450)).toBe('₹1,234.50');
	expect(rupees(1_00_00_000)).toBe('₹1,00,000');
});
