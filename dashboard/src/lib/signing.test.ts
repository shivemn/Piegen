import { describe, expect, it } from 'vitest';
import { importSeed, KeyFormatError, newNonce, sign, stringToSign } from './signing.js';

// The same vector is pinned in gateway/internal/auth and mcp-server/test.
const SEED = btoa(String.fromCharCode(...Array.from({ length: 32 }, (_, i) => i)));
const SIG = 'cAp7TVMhnfnEKc7YB4LXtRkGVEuKP9etr77E/olQsDR5FtIRUGMCuwz5iNYpTpCjweryklXRYA6v0vG9EOZ4AA==';

describe('signing', () => {
	it('signs the shared vector exactly as the gateway expects', async () => {
		const key = await importSeed(SEED);
		expect(key.extractable).toBe(false);
		const body = new TextEncoder().encode('{"amount_paise":45000}');
		const h = await sign({ method: 'post', requestURI: '/v1/intents', keyId: 'agt_01', key, body, timestamp: 1764756000, nonce: 'n0nce-1234567890ab' });
		expect(h).toEqual({
			'Piegen-Key-Id': 'agt_01',
			'Piegen-Timestamp': '1764756000',
			'Piegen-Nonce': 'n0nce-1234567890ab',
			'Piegen-Signature': SIG
		});
	});

	it('hashes an empty body as zero bytes', async () => {
		expect(await stringToSign('GET', '/v1/users/me', 'usr_1', 1, 'n', new Uint8Array())).toMatch(
			/e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855$/
		);
	});

	it('makes well-formed, unique nonces', () => {
		const all = new Set(Array.from({ length: 500 }, newNonce));
		expect(all.size).toBe(500);
		for (const n of all) expect(n).toMatch(/^[A-Za-z0-9_-]{22}$/);
	});

	it('refuses keys that are not a 32-byte seed', async () => {
		await expect(importSeed('not base64!')).rejects.toBeInstanceOf(KeyFormatError);
		await expect(importSeed(btoa('short'))).rejects.toThrow(/5 bytes/);
	});
});
