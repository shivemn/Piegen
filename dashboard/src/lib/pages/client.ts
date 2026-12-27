import { Client, type DemoRun } from '../api.js';
import * as keystore from '../keystore.js';
import { signMandate } from '../mandate.js';
import { checked, receipt } from './ledger.js';
import { scenarios, type Context, type Outcome } from './worker.js';
import { addMandate, apply, emit, id, now, refund, review, starter, ttl, type State } from './state.js';

async function pinHash(pin: string, salt: Uint8Array<ArrayBuffer>) {
	const key = await crypto.subtle.importKey('raw', new TextEncoder().encode(pin), 'PBKDF2', false, ['deriveBits']);
	const bits = await crypto.subtle.deriveBits({ name: 'PBKDF2', salt, iterations: 600000, hash: 'SHA-256' }, key, 256);
	return btoa(String.fromCharCode(...new Uint8Array(bits)));
}

export async function createSandbox() {
	const pair = await crypto.subtle.generateKey('Ed25519', false, ['sign', 'verify']) as CryptoKeyPair;
	const { expires, terms, user_id } = starter(Date.now(), id());
	const pages: State = {
		publicKey: pair.publicKey, orders: [], approvals: [], events: [], rows: [], mandates: [],
		agent: { id: terms.agent_id, name: 'Shopping agent', status: 'active', created_at: now() }
	};
	await addMandate(pages, user_id, await signMandate(pair.privateKey, user_id, terms));
	const record = { userId: user_id, gateway: location.origin, name: 'Demo visitor', key: pair.privateKey, expires, pages };
	await keystore.save(record);
	return record;
}

function required<T>(item: T | undefined): T {
	if (!item) throw new Error('This item is unavailable in your sandbox.');
	return item;
}

// A simulator with no gateway credentials or shared balance. Every mutation runs
// under a browser-wide lock against a fresh copy and commits the entire snapshot.
export class PagesClient extends Client {
	private notify?: (s: State) => void;

	override async request<T>(): Promise<T> {
		throw new Error('Gateway-only operation. Use a self-hosted Piegen account.');
	}

	private async access<T>(run: (s: State) => T | Promise<T>, write = false): Promise<T> {
		return navigator.locks.request('piegen-pages', async () => {
			const record = await keystore.load();
			if (!record?.pages || record.userId !== this.userId || !(Date.parse(record.expires ?? '') > Date.now())) {
				throw new Error('This sandbox ended. Sign out and start a new demo.');
			}
			const s = record.pages;
			const current = Date.now();
			for (const m of s.mandates) m.usable = m.status === 'active' && Date.parse(m.valid_until) > current;
			let changed = false;
			for (const a of s.approvals) {
				if (a.status === 'pending' && Date.parse(a.expires_at) <= current) {
					await review(s, a, 'expired');
					changed = true;
				}
			}
			const result = await run(s);
			if (changed || write) await keystore.updateSandbox(record);
			this.notify?.(s);
			return result;
		});
	}

	override async me() { return { id: this.userId, name: 'Demo visitor' }; }
	override async demoScenarios() { return scenarios; }
	override agents() { return this.access(s => [s.agent]); }
	override mandates() { return this.access(s => [...s.mandates].reverse()); }
	override approvals() { return this.access(s => s.approvals.filter(a => a.status === 'pending')); }
	override payments(mandate: string) { return this.access(s => s.orders.filter(p => p.mandate_id === mandate)); }
	override saveMandate(body: Awaited<ReturnType<typeof signMandate>>) {
		return this.access(s => addMandate(s, this.userId, body), true);
	}

	override revokeMandate(mandate: string) {
		return this.access(async s => {
			const m = required(s.mandates.find(x => x.id === mandate));
			m.usable = false;
			m.status = 'revoked';
			for (const a of s.approvals) if (a.mandate_id === mandate && a.status === 'pending') await review(s, a, 'denied');
			return m;
		}, true);
	}

	override runDemo(scenario: string): Promise<DemoRun> {
		return this.access(async s => {
			const sc = required(scenarios.find(x => x.name === scenario));
			const m = s.mandates[0];
			if (!m.usable || s.agent.status !== 'active') throw new Error('This checkout needs an active agent and starter mandate.');
			if (s.orders.length >= 100) throw new Error('Demo limit reached. Sign out to start a new sandbox.');
			const time = Date.now();
			const recent = s.orders.filter(p => time - Date.parse(p.created_at) < ttl && ['settled', 'pending_approval'].includes(p.state));
			const context: Context = {
				scenario, remaining: m.remaining_paise,
				recentTotal: recent.reduce((total, p) => total + p.amount_paise, 0),
				repeats: [...new Set(recent.map(p => p.amount_paise))],
				attempts: s.orders.filter(p => time - Date.parse(p.created_at) < 60000).length,
				approvals: s.approvals.filter(a => time - Date.parse(a.created_at) < 3600000).length
			};
			const response = await fetch('/sandbox/checkout', {
				method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(context),
				credentials: 'omit', redirect: 'error', signal: AbortSignal.timeout(12000)
			});
			if (!response.ok || !response.headers.get('Content-Type')?.includes('application/json')) {
				throw new Error('The Cloudflare sandbox is unavailable. Try again later.');
			}
			const { payments } = await response.json() as { payments: Outcome[] };
			const run: DemoRun = { scenario, task: sc.what, steps: [{ kind: 'open', text: sc.title }], payments: [] };
			for (const item of payments) {
				run.steps.push({ kind: 'pay', text: item.purpose + ' · ' + item.payee_vpa });
				run.payments.push(await apply(s, item));
			}
			return run;
		}, true);
	}

	override setPIN(pin: string, current: string) {
		return this.access(async s => {
			if (!/^\d{4,8}$/.test(pin)) throw new Error('Use 4 to 8 digits.');
			if (s.pin && await pinHash(current, s.pin.salt) !== s.pin.hash) throw new Error('Incorrect current PIN.');
			const salt = crypto.getRandomValues(new Uint8Array(16));
			s.pin = { salt, hash: await pinHash(pin, salt) };
		}, true);
	}

	override approve(intent: string, pin?: string) {
		return this.access(async s => {
			const a = required(s.approvals.find(x => x.intent_id === intent));
			if (a.step_up && (!s.pin || !pin || await pinHash(pin, s.pin.salt) !== s.pin.hash)) throw new Error('Incorrect demo PIN.');
			return review(s, a, 'approved');
		}, true);
	}

	override deny(intent: string) {
		return this.access(s => review(s, required(s.approvals.find(a => a.intent_id === intent)), 'denied'), true);
	}

	override undo(intent: string) {
		return this.access(s => refund(s, required(s.orders.find(p => p.id === intent))), true);
	}

	override contain(agent: string) {
		return this.access(async s => {
			if (agent !== s.agent.id) throw new Error('Unknown agent.');
			const already_revoked = s.agent.status === 'revoked';
			s.agent.status = 'revoked';
			const pending = s.approvals.filter(a => a.status === 'pending');
			for (const a of pending) await review(s, a, 'denied');
			const reversed: string[] = [];
			let recovered_paise = 0;
			for (const p of s.orders.filter(x => x.undo?.possible)) {
				await refund(s, p);
				reversed.push(p.id);
				recovered_paise += p.amount_paise;
			}
			emit(s, 'agent.contained', { reversed });
			return { agent_id: agent, already_revoked, approvals_cancelled: pending.length, recovered_paise,
				reversed, reversing: [], failed: [], irreversible: [], in_flight: 0 };
		}, true);
	}

	override reinstate(agent: string) {
		return this.access(s => {
			if (s.agent.id !== agent || s.agent.status !== 'suspended') throw new Error('Only suspended agents can be reinstated.');
			s.agent.status = 'active';
			emit(s, 'agent.reinstated', {});
			return { status: s.agent.status };
		}, true);
	}

	override ledger(before = 0, limit = 50) {
		return this.access(async s => (await checked(s.rows)).filter(r => !before || r.seq < before).reverse().slice(0, limit));
	}

	override verifyLedger() {
		return this.access(async s => {
			const rows = await checked(s.rows);
			const broken = rows.find(r => !r.hash_ok || !r.link_ok);
			return { ok: !broken, rows: rows.length, first_broken_seq: broken?.seq, head_seq: rows.at(-1)?.seq, head_hash: rows.at(-1)?.hash };
		});
	}

	override receipt(intent: string) {
		return this.access(async s => {
			const rows = await checked(s.rows);
			if (rows.some(r => !r.hash_ok || !r.link_ok)) throw new Error('Cannot sign a broken ledger.');
			return receipt(rows, required(s.orders.find(p => p.id === intent)), this.signingKey, s.publicKey);
		});
	}

	override async stream(last: string, signal: AbortSignal) {
		let offset = Number(last) || 0;
		const body = new ReadableStream<Uint8Array>({
			start: controller => {
				const flush = (s: State) => {
					for (const e of s.events.slice(offset)) {
						controller.enqueue(new TextEncoder().encode('id: ' + e.id + '\nevent: ' + e.event + '\ndata: ' + e.data + '\n\n'));
						offset++;
					}
				};
				this.notify = flush;
				const close = () => {
					if (this.notify !== flush) return;
					this.notify = undefined;
					clearInterval(timer);
					controller.close();
				};
				// Also observe expiry and changes in other tabs. No network polling.
				const refresh = () => { void this.access(() => {}).catch(close); };
				const timer = setInterval(refresh, 5000);
				signal.addEventListener('abort', close, { once: true });
				if (signal.aborted) close();
				else refresh();
			}
		});
		return new Response(body, { headers: { 'Content-Type': 'text/event-stream' } });
	}
}
