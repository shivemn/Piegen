// Who is signed in, for the whole app.
import { starterTerms } from './sandbox.js';
import { ApiError, Client, gatewayOrigin } from './api.js';
import * as keystore from './keystore.js';
import { signMandate } from './mandate.js';
import { importSeed } from './signing.js';

export const PAGES = import.meta.env.VITE_PIEGEN_PAGES === 'on';
export const DEFAULT_GATEWAY = import.meta.env.VITE_PIEGEN_GATEWAY_URL ?? 'http://localhost:8080';
/** A build for the public demo offers a sandbox instead of asking for a key. */
export const DEMO = import.meta.env.VITE_PIEGEN_DEMO === 'on';
export const isSandbox = (userId: string | undefined) => !!userId?.startsWith('usr_sbx_');

class Session {
	ready = $state(false);
	notice = $state('');
	private expiry?: ReturnType<typeof setTimeout>;

	private scheduleExpiry(iso: string) {
		clearTimeout(this.expiry);
		this.expiry = setTimeout(() => {
			void this.signOut();
			this.notice = 'The daily sandbox reset ended this session. Start a new demo to continue.';
		}, Math.max(0, Date.parse(iso) - Date.now()));
	}
	user = $state<{ id: string; name: string; gateway: string } | null>(null);
	client = $state<Client | null>(null);

	/** Restores a session saved in this browser. */
	async restore() {
		try {
			const s = await keystore.load();
			if (s) {
				if (isSandbox(s.userId)) {
					if (!s.expires || !(Date.parse(s.expires) > Date.now()) || (PAGES ? !s.pages || s.gateway !== location.origin : !!s.pages || s.gateway !== gatewayOrigin(DEFAULT_GATEWAY))) {
						this.notice = 'Your sandbox expired. Start a new demo to continue.';
						await keystore.clear();
						return;
					}
					this.scheduleExpiry(s.expires);
				}
				const Adapter = PAGES && s.pages ? (await import('./pages/client.js')).PagesClient : Client;
				this.client = new Adapter(s.gateway, s.userId, s.key);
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
		if (PAGES) {
			const { createSandbox, PagesClient } = await import('./pages/client.js');
			const s = await createSandbox();
			this.scheduleExpiry(s.expires);
			this.client = new PagesClient(s.gateway, s.userId, s.key);
			this.user = { id: s.userId, name: s.name, gateway: s.gateway };
			return;
		}
		const base = gatewayOrigin(gateway);
		const pair = (await crypto.subtle.generateKey({ name: 'Ed25519' }, false, ['sign', 'verify'])) as CryptoKeyPair;
		const pub = new Uint8Array(await crypto.subtle.exportKey('raw', pair.publicKey));
		const resp = await fetch(`${base}/v1/demo/sandboxes`, {
			method: 'POST', redirect: 'error', credentials: 'omit', cache: 'no-store', signal: AbortSignal.timeout(90000),
			headers: { 'Content-Type': 'application/json' },
			body: JSON.stringify({ public_key: btoa(String.fromCharCode(...pub)) })
		});
		const sb = await resp.json().catch(() => ({}));
		if (!resp.ok) throw new ApiError(resp.status, sb.error ?? `http_${resp.status}`, sb.message ?? resp.statusText);
		const client = new Client(base, sb.user_id, pair.privateKey);
		const terms = starterTerms(sb);
		await client.saveMandate(await signMandate(pair.privateKey, sb.user_id, terms));
		const me = await client.me();
		if (me.id !== sb.user_id) throw new Error('Unexpected sandbox identity');
		this.scheduleExpiry(sb.expires);
		try {
			await keystore.save({ gateway: client.base, userId: me.id, name: me.name, key: pair.privateKey, expires: sb.expires });
		} catch {
			// this tab only
		}
		this.client = client;
		this.user = { id: me.id, name: me.name, gateway: client.base };
	}

	async signOut() {
		clearTimeout(this.expiry);
		this.notice = '';
		this.client = null;
		this.user = null;
		try {
			await keystore.clear();
		} catch {
			this.notice = 'Browser storage could not be cleared. Clear site data before leaving a shared device.';
		}
	}
}

export const session = new Session();
