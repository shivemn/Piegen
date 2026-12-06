import type { LedgerRow } from './api.js';

/** A row of the explorer, or a note that other accounts' rows sit in between. */
export type Item = { kind: 'row'; row: LedgerRow } | { kind: 'gap'; from: number; to: number };

/** Interleaves a newest-first page of rows with the gaps between them. */
export function withGaps(rows: LedgerRow[]): Item[] {
	const out: Item[] = [];
	rows.forEach((row, i) => {
		out.push({ kind: 'row', row });
		const next = rows[i + 1];
		if (next && row.seq - next.seq > 1) out.push({ kind: 'gap', from: next.seq + 1, to: row.seq - 1 });
	});
	return out;
}

/** What's wrong with a row, in words, or '' when it checks out. */
export function problem(r: LedgerRow): string {
	if (!r.hash_ok) return "Its contents don't match its hash: it was changed after it was written.";
	if (!r.link_ok)
		return r.seq === 1
			? "It doesn't start the chain the way the first row must."
			: `It doesn't point at row #${r.seq - 1}'s hash: the row before it was changed or removed.`;
	return '';
}
