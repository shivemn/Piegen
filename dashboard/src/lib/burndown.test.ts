import { expect, it } from 'vitest';
import { burndown } from './burndown.js';

it('steps down at each settled payment and ignores the rest', () => {
	const pts = burndown(200000, 0, 1000, 500, [
		{ state: 'settled', updated_at: new Date(300).toISOString(), amount_paise: 50000, payee_vpa: 'b' },
		{ state: 'denied', updated_at: new Date(150).toISOString(), amount_paise: 499900, payee_vpa: 'x' },
		{ state: 'settled', updated_at: new Date(100).toISOString(), amount_paise: 16400, payee_vpa: 'a' },
		{ state: 'reversed', updated_at: new Date(200).toISOString(), amount_paise: 9000, payee_vpa: 'r' }
	]);
	expect(pts.map((p) => [p.t, p.left])).toEqual([[0, 200000], [100, 183600], [300, 133600], [500, 133600]]);
	expect(pts[1]!.payment).toEqual({ payee: 'a', paise: 16400 });
});
