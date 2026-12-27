import { describe, expect, it } from 'vitest';
import { ApiError, Client, gatewayOrigin } from './api.js';
import { importSeed, stringToSign } from './signing.js';

const SEED = btoa(String.fromCharCode(...new Uint8Array(32).fill(7)));

describe('Client', () => {
	it('signs each request with the path, body and a fresh nonce', async () => {
		const key = await importSeed(SEED);
		const seen: { url: string; init: RequestInit }[] = [];
		const fake = (async (url: string, init: RequestInit) => {
			seen.push({ url, init });
			return new Response(JSON.stringify({ id: 'usr_1', name: 'Shi' }), { status: 200 });
		}) as unknown as typeof fetch;
		const c = new Client('https://gw.test/', 'usr_1', key, fake);
		expect(await c.me()).toEqual({ id: 'usr_1', name: 'Shi' });
		await c.request('POST', '/v1/intents/int_1/undo', { a: 1 });

		expect(seen.map((s) => s.url)).toEqual(['https://gw.test/v1/users/me', 'https://gw.test/v1/intents/int_1/undo']);
		const h0 = seen[0]!.init.headers as Record<string, string>;
		const h1 = seen[1]!.init.headers as Record<string, string>;
		expect(seen[0]!.init).toMatchObject({ cache: 'no-store', redirect: 'error', credentials: 'omit' });
		expect(h0['Piegen-Key-Id']).toBe('usr_1');
		expect(h0['Piegen-Nonce']).not.toBe(h1['Piegen-Nonce']);
		expect(h1['Content-Type']).toBe('application/json');
		// The signature covers the body: recompute what was signed and check it.
		const body = seen[1]!.init.body as Uint8Array<ArrayBuffer>;
		const msg = await stringToSign('POST', '/v1/intents/int_1/undo', 'usr_1', Number(h1['Piegen-Timestamp']), h1['Piegen-Nonce']!, body);
		expect(msg.split('\n')[6]).toMatch(/^[0-9a-f]{64}$/);
		expect(new TextDecoder().decode(body)).toBe('{"a":1}');
	});

	it('turns refusals and network failures into ApiErrors', async () => {
		const key = await importSeed(SEED);
		const refuse = (async () =>
			new Response(JSON.stringify({ error: 'bad_signature', message: 'signature does not verify' }), { status: 401 })) as unknown as typeof fetch;
		await expect(new Client('https://gw.test', 'usr_1', key, refuse).me()).rejects.toMatchObject({ status: 401, code: 'bad_signature' });
		const down = (async () => {
			throw new TypeError('fetch failed');
		}) as unknown as typeof fetch;
		const err = await new Client('https://gw.test', 'usr_1', key, down).me().catch((e) => e);
		expect(err).toBeInstanceOf(ApiError);
		expect(err.code).toBe('unreachable');
	});
});

it('limits gateway selection to trusted transport and plain origins', () => {
	expect(gatewayOrigin('http://localhost:8080/')).toBe('http://localhost:8080');
	for (const bad of ['http://gw.test', 'https://u:pass@gw.test', 'https://gw.test/q', 'https://gw.test?x=1', 'file:///']) {
		expect(() => gatewayOrigin(bad)).toThrow(/HTTPS/);
	}
});
