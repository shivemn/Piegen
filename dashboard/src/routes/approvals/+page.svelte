<script lang="ts">
	import { ApiError, type Approval } from '#lib/api.js';
	import { feed } from '#lib/feed.svelte.js';
	import { rupees } from '#lib/money.js';
	import { reason } from '#lib/reasons.js';
	import { session } from '#lib/session.svelte.js';

	let items = $state<Approval[] | null>(null);
	let error = $state('');
	let pins = $state<Record<string, string>>({});
	let busy = $state<Record<string, 'approve' | 'deny'>>({});
	let rowError = $state<Record<string, string>>({});
	let done = $state<{ id: string; text: string }[]>([]);
	let now = $state(Date.now());

	let generation = 0;
	async function load() {
		const client = session.client;
		if (!client) return;
		const pending = ++generation;
		try {
			const data = await client.approvals();
			if (pending !== generation) return;
			items = data.filter((x) => x.status === 'pending');
			error = '';
		} catch (e) {
			if (pending === generation) error = (e as Error).message;
		}
	}

	let current = $state('');
	let next = $state('');
	let confirm = $state('');
	let saving = $state(false);
	let pinMessage = $state('');
	async function savePIN(event: SubmitEvent) {
		event.preventDefault();
		if (!session.client || saving) return;
		if (next !== confirm) {
			pinMessage = 'The new PINs do not match.';
			return;
		}
		saving = true;
		pinMessage = '';
		try {
			await session.client.setPIN(next, current);
			pinMessage = 'Approval PIN saved.';
		} catch (e) {
			pinMessage = (e as Error).message;
		} finally {
			saving = false;
			current = next = confirm = '';
		}
	}

	// Reload whenever the stream reports a payment waiting or decided.
	$effect(() => {
		void feed.status;
		void feed.waiting;
		void feed.rows.length;
		load();
	});
	$effect(() => {
		const t = setInterval(() => (now = Date.now()), 1000);
		return () => clearInterval(t);
	});

	async function decide(a: Approval, approve: boolean) {
		if (!session.client) return;
		if (approve && a.step_up && !/^\d{4,8}$/.test(pins[a.intent_id] ?? '')) {
			rowError[a.intent_id] = 'Enter your PIN to approve this one.';
			return;
		}
		busy[a.intent_id] = approve ? 'approve' : 'deny';
		rowError[a.intent_id] = '';
		try {
			if (approve) await session.client.approve(a.intent_id, a.step_up ? pins[a.intent_id] : undefined);
			else await session.client.deny(a.intent_id);
			done = [{ id: a.intent_id, text: `${approve ? 'Approved' : 'Denied'} ${rupees(a.amount_paise)} to ${a.payee_vpa}.` }, ...done].slice(0, 5);
			generation++;
			items = items?.filter((x) => x.intent_id !== a.intent_id) ?? null;
			void load();
		} catch (e) {
			const err = e as ApiError;
			rowError[a.intent_id] = err.message;
			if (err.code === 'already_decided' || err.code === 'approval_expired') load();
		} finally {
			delete busy[a.intent_id];
			delete pins[a.intent_id];
		}
	}

	function left(iso: string) {
		const s = Math.max(0, Math.round((Date.parse(iso) - now) / 1000));
		return s === 0 ? 'Expired' : s < 60 ? `${s}s left` : `${Math.floor(s / 60)} min ${String(s % 60).padStart(2, '0')}s left`;
	}
</script>

<h1 class="title text-4xl">Approvals</h1>
<p class="mt-3 max-w-xl text-slate">
	Payments your agents asked for that need your yes or no. The money is held until you answer; if you don't, the payment doesn't go ahead.
</p>

{#if done.length}
	<ul class="mt-6 space-y-1 text-sm" aria-live="polite">
		{#each done as d (d.id)}<li class="text-slate">{d.text}</li>{/each}
	</ul>
{/if}

{#if error}
	<p class="mt-8 border-l-4 border-deny bg-white px-4 py-3 text-deny" role="alert">{error} <button class="underline" onclick={load}>Retry</button></p>
{:else if items === null}
	<p class="mt-8 text-slate">Loading…</p>
{:else if items.length === 0}
	<p class="mt-8 border-l-4 border-line bg-white px-4 py-4">No payments are waiting for you.</p>
{:else}
	<ul class="mt-8 space-y-4">
		{#each items as a (a.intent_id)}
			<li class="border-l-4 border-ask bg-white px-5 py-5" data-approval={a.intent_id}>
				<div class="flex flex-wrap items-baseline justify-between gap-x-6 gap-y-1">
					<span class="amount text-4xl">{rupees(a.amount_paise)}</span>
					<span class="text-sm tabular-nums text-slate">{left(a.expires_at)}</span>
				</div>
				<p class="mt-1 text-lg font-semibold">{a.payee_vpa}</p>
				<p class="text-sm text-slate">{a.purpose || 'No purpose given'}, asked by {a.agent_id} under {a.mandate_id}</p>
				{#if a.reasons.length}
					<p class="mt-3 text-sm font-medium">Why you're being asked</p>
					<ul class="mt-1 list-disc pl-5 text-sm">
						{#each a.reasons as r}<li>{reason(r)}</li>{/each}
					</ul>
				{/if}
				<div class="mt-4 flex flex-wrap items-end gap-3">
					{#if a.step_up}
						<label class="block">
							<span class="text-sm font-medium">Your PIN</span>
							<input class="mt-1 block w-32 rounded-md border border-line px-3 py-2 tracking-widest" type="password" inputmode="numeric"
								autocomplete="off" maxlength="8" bind:value={pins[a.intent_id]} />
						</label>
					{/if}
					<button class="rounded-md bg-ink px-4 py-2.5 font-semibold text-paper hover:bg-ink-soft disabled:opacity-60"
						disabled={!!busy[a.intent_id] || Date.parse(a.expires_at) <= now} onclick={() => decide(a, true)}>
						{busy[a.intent_id] === 'approve' ? 'Approving…' : `Approve ${rupees(a.amount_paise)}`}
					</button>
					<button class="rounded-md border border-deny px-4 py-2.5 font-semibold text-deny hover:bg-deny/5 disabled:opacity-60"
						disabled={!!busy[a.intent_id] || Date.parse(a.expires_at) <= now} onclick={() => decide(a, false)}>
						{busy[a.intent_id] === 'deny' ? 'Denying…' : 'Deny'}
					</button>
				</div>
				{#if rowError[a.intent_id]}<p class="mt-3 text-sm text-deny" role="alert">{rowError[a.intent_id]}</p>{/if}
			</li>
		{/each}
	</ul>
{/if}

<details class="mt-8 rounded-xl border border-line bg-white p-5">
	<summary class="cursor-pointer font-semibold">Set or change your approval PIN</summary>
	<p class="mt-2 text-slate">Use 4 to 8 digits for approvals in Piegen. Never use your bank or UPI PIN.</p>
	<form class="mt-4 grid gap-4 sm:grid-cols-3" onsubmit={savePIN}>
		<label>Current PIN (if set)
			<input class="mt-1 block w-full rounded-md border border-line p-2" type="password" inputmode="numeric" autocomplete="off" pattern={'[0-9]{4,8}'} maxlength="8" bind:value={current} />
		</label>
		<label>New PIN
			<input class="mt-1 block w-full rounded-md border border-line p-2" type="password" inputmode="numeric" autocomplete="off" pattern={'[0-9]{4,8}'} maxlength="8" required bind:value={next} />
		</label>
		<label>Repeat new PIN
			<input class="mt-1 block w-full rounded-md border border-line p-2" type="password" inputmode="numeric" autocomplete="off" pattern={'[0-9]{4,8}'} maxlength="8" required bind:value={confirm} />
		</label>
		<button disabled={saving} class="rounded-md bg-ink p-2 font-semibold text-paper">{saving ? 'Saving…' : 'Save PIN'}</button>
		<p role="status" class="sm:col-span-2">{pinMessage}</p>
	</form>
</details>
