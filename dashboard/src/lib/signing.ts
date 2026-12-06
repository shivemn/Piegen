// Request signing in the browser, as in docs/request-signing.md: Ed25519
// over the method, URI, key id, timestamp, nonce and body hash. The key is
// a WebCrypto CryptoKey imported as non-extractable, so no script on the
// page can read it back.

export const VERSION_TAG = 'PIEGEN-ED25519-V1';

// An Ed25519 seed is wrapped in this fixed PKCS#8 prefix to import it.
const PKCS8_PREFIX = new Uint8Array([
	0x30, 0x2e, 0x02, 0x01, 0x00, 0x30, 0x05, 0x06, 0x03, 0x2b, 0x65, 0x70, 0x04, 0x22, 0x04, 0x20
]);

export class KeyFormatError extends Error {}

function fromBase64(s: string): Uint8Array {
	const bin = atob(s.trim());
	return Uint8Array.from(bin, (c) => c.charCodeAt(0));
}

function toBase64(b: Uint8Array): string {
	let s = '';
	for (const x of b) s += String.fromCharCode(x);
	return btoa(s);
}

function hex(b: ArrayBuffer): string {
	return [...new Uint8Array(b)].map((x) => x.toString(16).padStart(2, '0')).join('');
}

/** Imports a key from its 32-byte seed in base64 (piegen-keygen's private_seed). */
export async function importSeed(seedB64: string): Promise<CryptoKey> {
	let seed: Uint8Array;
	try {
		seed = fromBase64(seedB64);
	} catch {
		throw new KeyFormatError('That key is not base64. Paste the private_seed value from piegen-keygen.');
	}
	if (seed.length !== 32) {
		throw new KeyFormatError(`That key is ${seed.length} bytes; a Piegen key is 32 bytes, the private_seed from piegen-keygen.`);
	}
	const pkcs8 = new Uint8Array(48);
	pkcs8.set(PKCS8_PREFIX);
	pkcs8.set(seed, 16);
	seed.fill(0);
	try {
		return await crypto.subtle.importKey('pkcs8', pkcs8, { name: 'Ed25519' }, false, ['sign']);
	} finally {
		pkcs8.fill(0);
	}
}

/** The exact text that is signed. */
export async function stringToSign(method: string, requestURI: string, keyId: string, timestamp: number,
	nonce: string, body: BufferSource): Promise<string> {
	const bodyHash = hex(await crypto.subtle.digest('SHA-256', body));
	return [VERSION_TAG, method.toUpperCase(), requestURI, keyId, String(timestamp), nonce, bodyHash].join('\n');
}

/** A fresh nonce: base64url of 16 random bytes, 22 characters. */
export function newNonce(): string {
	return toBase64(crypto.getRandomValues(new Uint8Array(16))).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

export interface Signed {
	'Piegen-Key-Id': string;
	'Piegen-Timestamp': string;
	'Piegen-Nonce': string;
	'Piegen-Signature': string;
}

/** Signs one request and returns the headers to send with it. */
export async function sign(opts: {
	method: string;
	requestURI: string;
	keyId: string;
	key: CryptoKey;
	body?: BufferSource;
	timestamp?: number;
	nonce?: string;
}): Promise<Signed> {
	const timestamp = opts.timestamp ?? Math.floor(Date.now() / 1000);
	const nonce = opts.nonce ?? newNonce();
	const msg = await stringToSign(opts.method, opts.requestURI, opts.keyId, timestamp, nonce, opts.body ?? new Uint8Array());
	const sig = await crypto.subtle.sign({ name: 'Ed25519' }, opts.key, new TextEncoder().encode(msg));
	return {
		'Piegen-Key-Id': opts.keyId,
		'Piegen-Timestamp': String(timestamp),
		'Piegen-Nonce': nonce,
		'Piegen-Signature': toBase64(new Uint8Array(sig))
	};
}
