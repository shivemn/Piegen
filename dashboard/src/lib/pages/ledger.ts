import type { LedgerRow, Payment } from '../api.js';

const encode = (s: string) => new TextEncoder().encode(s);
const hex = (b: ArrayBuffer) => Array.from(new Uint8Array(b), n => n.toString(16).padStart(2, '0')).join('');
const bytes = (s: string) => Uint8Array.from(s.match(/../g) ?? [], pair => parseInt(pair, 16));
const digest = async (data: Uint8Array<ArrayBuffer>) => hex(await crypto.subtle.digest('SHA-256', data));
const zero = '0'.repeat(64);

function canonical(x: unknown): string {
	if (Array.isArray(x)) return '[' + x.map(canonical).join(',') + ']';
	if (typeof x !== 'object' || !x) return JSON.stringify(x);
	const map = x as Record<string, unknown>;
	return '{' + Object.keys(map).sort().map(k => JSON.stringify(k) + ':' + canonical(map[k])).join(',') + '}';
}

function payload(r: LedgerRow) {
	return digest(encode(canonical([r.agent_id, r.payee_vpa, r.amount_paise, r.created_at])));
}

// Same length prefixes and big-endian sequence as scripts/verify_receipt.py.
async function hash(r: LedgerRow) {
	const seq = new Uint8Array(8);
	new DataView(seq.buffer).setBigUint64(0, BigInt(r.seq));
	const packed = (s: string) => {
		const value = encode(s);
		const length = new Uint8Array(4);
		new DataView(length.buffer).setUint32(0, value.length);
		return [...length, ...value];
	};
	return digest(new Uint8Array([...bytes(r.prev_hash), ...seq, ...packed(r.intent_id), ...packed(r.event), ...bytes(r.payload_hash)]));
}

export async function append(rows: LedgerRow[], agent: string, p: Payment, event: string) {
	const row: LedgerRow = {
		seq: rows.length + 1, intent_id: p.id, agent_id: agent, amount_paise: p.amount_paise,
		payee_vpa: p.payee_vpa, created_at: p.updated_at, prev_hash: rows.at(-1)?.hash ?? zero,
		event, hash: '', payload_hash: '', hash_ok: true, link_ok: true
	};
	row.payload_hash = await payload(row);
	row.hash = await hash(row);
	rows.push(row);
}

export function checked(rows: LedgerRow[]) {
	return Promise.all(rows.map(async (r, i) => ({
		...r, hash_ok: r.seq === i + 1 && r.payload_hash === await payload(r) && r.hash === await hash(r),
		link_ok: r.prev_hash === (i ? rows[i - 1].hash : zero)
	})));
}

export async function receipt(rows: LedgerRow[], p: Payment, key: CryptoKey, publicKey: CryptoKey) {
	const ledger = rows.filter(r => r.intent_id === p.id);
	if (!ledger.length) throw new Error('This payment has no ledger entries yet.');
	const receipt = {
		version: 'piegen.sandbox.receipt.v1', source: 'browser simulation', intent_id: p.id, state: p.state,
		agent_id: ledger[0].agent_id, mandate_id: p.mandate_id, amount_paise: p.amount_paise, payee_vpa: p.payee_vpa,
		issued_at: new Date().toISOString(), ledger
	};
	const signature = await crypto.subtle.sign('Ed25519', key, encode(canonical(receipt)));
	const raw = new Uint8Array(await crypto.subtle.exportKey('raw', publicKey));
	return {
		receipt, public_key: btoa(String.fromCharCode(...raw)), key_id: 'sbx_' + (await digest(raw)).slice(0, 16),
		signature: btoa(String.fromCharCode(...new Uint8Array(signature)))
	};
}
