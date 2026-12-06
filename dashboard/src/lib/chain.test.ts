import { expect, it } from 'vitest';
import type { LedgerRow } from './api.js';
import { problem, withGaps } from './chain.js';

const row = (seq: number, ok = true, link = true) => ({ seq, hash_ok: ok, link_ok: link }) as LedgerRow;

it('marks where other accounts’ rows sit between the user’s', () => {
	expect(withGaps([row(9), row(8), row(4)]).map((i) => (i.kind === 'row' ? i.row.seq : `${i.from}-${i.to}`))).toEqual([9, 8, '5-7', 4]);
});

it('explains a broken row', () => {
	expect(problem(row(3))).toBe('');
	expect(problem(row(3, false))).toMatch(/changed after it was written/);
	expect(problem(row(3, true, false))).toMatch(/row #2/);
});
