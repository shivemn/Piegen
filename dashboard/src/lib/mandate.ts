// Mandates as the user signs them. The signing bytes are built here, in the
// browser, from the terms on screen, so the user signs what they see and
// not whatever a server sends back. They must match the gateway's
// domain.Mandate.SigningBytes byte for byte: Go's encoding/json output,
// which escapes <, >, & and U+2028/U+2029 (JSON.stringify doesn't).

export interface MandateTerms {
	id: string;
	version: number;
	agent_id: string;
	purpose: string;
	total_cap_paise: number;
	per_txn_cap_paise: number;
	approval_threshold_paise: number;
	allowed_payees: string[];
	allowed_categories: string[];
	valid_from: Date;
	valid_until: Date;
}

/** JSON.stringify for a string, escaped the way Go's encoding/json does. */
function goString(s: string): string {
	let out = '';
	for (const ch of JSON.stringify(s)) {
		const c = ch.codePointAt(0)!;
		// Go escapes these five; JSON.stringify leaves them as they are.
		out += c === 0x3c || c === 0x3e || c === 0x26 || c === 0x2028 || c === 0x2029 ? '\\u' + c.toString(16).padStart(4, '0') : ch;
	}
	return out;
}

const seconds = (d: Date) => Math.floor(d.getTime() / 1000);

/** The exact bytes the user signs, as text. */
export function signingText(userId: string, m: MandateTerms): string {
	const payees = m.allowed_payees.map((p) => p.toLowerCase()).sort();
	const cats = [...m.allowed_categories].sort();
	const list = (xs: string[]) => '[' + xs.map(goString).join(',') + ']';
	return (
		'{"kind":"piegen.mandate.v1"' +
		`,"id":${goString(m.id)}` +
		`,"version":${m.version}` +
		`,"user":${goString(userId)}` +
		`,"agent":${goString(m.agent_id)}` +
		`,"purpose":${goString(m.purpose)}` +
		`,"total_paise":${m.total_cap_paise}` +
		`,"per_txn_paise":${m.per_txn_cap_paise}` +
		`,"approval_paise":${m.approval_threshold_paise}` +
		`,"payees":${list(payees)}` +
		`,"categories":${list(cats)}` +
		`,"valid_from":${seconds(m.valid_from)}` +
		`,"valid_until":${seconds(m.valid_until)}}`
	);
}

function toBase64(b: Uint8Array): string {
	let s = '';
	for (const x of b) s += String.fromCharCode(x);
	return btoa(s);
}

/** The request body for POST /v1/mandates (or .../versions), signed. */
export async function signMandate(key: CryptoKey, userId: string, m: MandateTerms) {
	const bytes = new TextEncoder().encode(signingText(userId, m));
	const sig = new Uint8Array(await crypto.subtle.sign({ name: 'Ed25519' }, key, bytes));
	const whole = (d: Date) => new Date(seconds(d) * 1000).toISOString();
	return {
		id: m.id,
		version: m.version,
		agent_id: m.agent_id,
		purpose: m.purpose,
		total_cap_paise: m.total_cap_paise,
		per_txn_cap_paise: m.per_txn_cap_paise,
		approval_threshold_paise: m.approval_threshold_paise,
		allowed_payees: m.allowed_payees,
		allowed_categories: m.allowed_categories,
		valid_from: whole(m.valid_from),
		valid_until: whole(m.valid_until),
		signature: toBase64(sig)
	};
}
