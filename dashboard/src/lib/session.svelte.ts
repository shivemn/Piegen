// Who is signed in, for the whole app.
import { Client } from './api.js';
import * as keystore from './keystore.js';
import { importSeed } from './signing.js';

export const DEFAULT_GATEWAY = import.meta.env.VITE_PIEGEN_GATEWAY_URL ?? 'http://localhost:8080';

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
