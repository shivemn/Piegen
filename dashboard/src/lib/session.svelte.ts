// Who is signed in, for the whole app.
import { ApiError, Client } from './api.js';
import * as keystore from './keystore.js';
import { signMandate } from './mandate.js';
import { importSeed } from './signing.js';

export const DEFAULT_GATEWAY = import.meta.env.VITE_PIEGEN_GATEWAY_URL ?? 'http://localhost:8080';
/** A build for the public demo offers a sandbox instead of asking for a key. */
export const DEMO = import.meta.env.VITE_PIEGEN_DEMO === 'on';
export const isSandbox = (userId: string | undefined) => !!userId?.startsWith('usr_sbx_');

class Session {
	ready = $state(false);
	user = $state<{ id: string; name: string; gateway: string } | null>(null);
	client = $state<Client | null>(null);

	/** Restores a session saved in this browser. */
	async restore() {
		try {
			const s = await keystore.load();
			if (s) {
				this.client = new Client(s.gateway, s.userId, s.key);
				this.user = { id: s.userId, name: s.name, gateway: s.gateway };
			}
		} catch {
			// no IndexedDB (private window): sign in every time
		} finally {
			this.ready = true;
		}
	}

	/** Imports the key, checks it with the gateway, and keeps it in this browser. */
	async signIn(gateway: string, userId: string, seed: string) {
		const key = await importSeed(seed);
		const client = new Client(gateway, userId.trim(), key);
		const me = await client.me();
		try {
			await keystore.save({ gateway: client.base, userId: me.id, name: me.name, key });
		} catch {
			// signed in for this tab only
		}
		this.client = client;
		this.user = { id: me.id, name: me.name, gateway: client.base };
	}

	/**
	 * Starts a demo sandbox. This browser makes the user's key (it can't be
	 * exported), the gateway makes a user and an agent for it, and the
	 * browser signs the starter mandate, as any user would.
	 */
	async startDemo(gateway: string) {
		const base = gateway.replace(/\/+$/, '');
		const pair = (await crypto.subtle.generateKey({ name: 'Ed25519' }, false, ['sign', 'verify'])) as CryptoKeyPair;
		const pub = new Uint8Array(await crypto.subtle.exportKey('raw', pair.publicKey));
		const resp = await fetch(`${base}/v1/demo/sandboxes`, {
			method: 'POST',
			headers: { 'Content-Type': 'application/json' },
			body: JSON.stringify({ public_key: btoa(String.fromCharCode(...pub)) })
		});
		const sb = await resp.json().catch(() => ({}));
		if (!resp.ok) throw new ApiError(resp.status, sb.error ?? `http_${resp.status}`, sb.message ?? resp.statusText);
		const client = new Client(base, sb.user_id, pair.privateKey);
		const t = sb.mandate;
		await client.saveMandate(
			await signMandate(pair.privateKey, sb.user_id, { ...t, valid_from: new Date(t.valid_from), valid_until: new Date(t.valid_until) })
		);
		const me = await client.me();
		try {
			await keystore.save({ gateway: client.base, userId: me.id, name: me.name, key: pair.privateKey });
		} catch {
			// this tab only
		}
		this.client = client;
		this.user = { id: me.id, name: me.name, gateway: client.base };
	}

	async signOut() {
		this.client = null;
		this.user = null;
		try {
			await keystore.clear();
		} catch {
			// nothing saved
		}
	}
}

export const session = new Session();
