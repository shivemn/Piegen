<script lang="ts">
	import type { Mandate } from '#lib/api.js';
	import Budget from '#lib/components/Budget.svelte';
	import { rupees } from '#lib/money.js';
	import { session } from '#lib/session.svelte.js';

	let items = $state<Mandate[] | null>(null);
	let error = $state('');
	let revoking = $state('');

	const load = () =>
		session.client
			?.mandates()
			.then((m) => (items = m))
			.catch((e) => (error = e.message));
	$effect(() => {
		load();
	});

	async function revoke(m: Mandate) {
		if (!confirm(`Revoke ${m.id}? ${m.agent_id} won't be able to pay under it again. Payments already made stay paid.`)) return;
		revoking = m.id;
		try {
			await session.client?.revokeMandate(m.id);
			await load();
		} catch (e) {
			error = (e as Error).message;
		} finally {
			revoking = '';
		}
	}
	const day = (iso: string) => new Date(iso).toLocaleDateString('en-IN', { day: 'numeric', month: 'short' });
	const statusText = (m: Mandate) =>
		m.status === 'revoked' ? 'Revoked' : m.status === 'superseded' ? 'Replaced' : m.usable ? `Until ${day(m.valid_until)}` : 'Ended';
</script>

<div class="flex flex-wrap items-end justify-between gap-4">
	<div>
		<h1 class="title text-4xl">Mandates</h1>
		<p class="mt-3 max-w-xl text-slate">What each agent may spend, on what, and until when. You sign each one with your key.</p>
	</div>
	<a href="/mandates/new" class="rounded-md bg-ink px-4 py-2.5 font-semibold text-paper hover:bg-ink-soft">New mandate</a>
</div>

{#if error}
	<p class="mt-8 border-l-4 border-deny bg-white px-4 py-3 text-deny" role="alert">{error}</p>
{/if}
{#if items === null}
	<p class="mt-8 text-slate">Loading…</p>
{:else if items.length === 0}
	<p class="mt-8 border-l-4 border-line bg-white px-4 py-4">No mandates yet. Create one to let an agent pay.</p>
{:else}
	<ul class="mt-8 space-y-3">
		{#each items as m (m.id)}
			<li class="border-l-4 {m.usable ? 'border-ink' : 'border-line'} bg-white px-5 py-4">
				<div class="flex flex-wrap items-baseline justify-between gap-x-6 gap-y-1">
					<h2 class="text-lg font-semibold">{m.purpose}</h2>
					<span class="text-sm text-slate">{statusText(m)}</span>
				</div>
				<p class="text-sm text-slate">
					<a class="underline-offset-4 hover:underline" href="/agents/{m.agent_id}">{m.agent_id}</a>, {m.id} v{m.version}
				</p>
				<div class="mt-3 max-w-md"><Budget cap={m.total_cap_paise} spent={m.spent_paise} held={m.held_paise} /></div>
				<p class="mt-3 text-sm">
					Up to {rupees(m.per_txn_cap_paise)} a payment; you're asked above {rupees(m.approval_threshold_paise)}.
					Pays {[...m.allowed_payees, ...m.allowed_categories.map((c) => `any ${c} shop`)].join(', ')}.
				</p>
				{#if m.status === 'active'}
					<button class="mt-3 text-sm text-deny underline-offset-4 hover:underline disabled:opacity-60" disabled={revoking === m.id}
						onclick={() => revoke(m)}>{revoking === m.id ? 'Revoking…' : 'Revoke'}</button>
				{/if}
			</li>
		{/each}
	</ul>
{/if}
