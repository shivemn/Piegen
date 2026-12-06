// The points of a mandate's burn-down: what was left after each settled
// payment, from the cap at the start to now (or the end of the mandate).
export interface Point {
	t: number; // ms since epoch
	left: number; // paise
	payment?: { payee: string; paise: number };
}

export function burndown(
	cap: number,
	from: number,
	until: number,
	now: number,
	payments: { state: string; updated_at: string; amount_paise: number; payee_vpa: string }[]
): Point[] {
	const spent = payments
		.filter((p) => p.state === 'settled')
		.map((p) => ({ t: Date.parse(p.updated_at), paise: p.amount_paise, payee: p.payee_vpa }))
		.sort((a, b) => a.t - b.t);
	const pts: Point[] = [{ t: from, left: cap }];
	let left = cap;
	for (const s of spent) {
		left -= s.paise;
		pts.push({ t: Math.max(from, s.t), left, payment: { payee: s.payee, paise: s.paise } });
	}
	pts.push({ t: Math.max(pts.at(-1)!.t, Math.min(now, until)), left });
	return pts;
}
