<script lang="ts">
	import type { Approval } from '#lib/api.js';
	import { rupees } from '#lib/money.js';
	import { session } from '#lib/session.svelte.js';

	let items = $state<Approval[] | null>(null);
	let error = $state('');

	$effect(() => {
		session.client
			?.approvals()
			.then((a) => (items = a))
			.catch((e) => (error = e.message));
	});
	const until = (iso: string) => new Date(iso).toLocaleTimeString('en-IN', { hour: 'numeric', minute: '2-digit' });
</script>

<h1 class="title text-4xl">Approvals</h1>
<p class="mt-3 max-w-xl text-slate">Payments your agents asked for that need your yes or no.</p>

{#if error}
	<p class="mt-8 border-l-4 border-deny bg-white px-4 py-3 text-deny" role="alert">{error}</p>
{:else if items === null}
	<p class="mt-8 text-slate">Loading…</p>
{:else if items.length === 0}
	<p class="mt-8 border-l-4 border-line bg-white px-4 py-4">No payments are waiting for you.</p>
{:else}
	<ul class="mt-8 space-y-3">
		{#each items as a (a.intent_id)}
			<li class="flex flex-wrap items-baseline gap-x-5 gap-y-1 border-l-4 border-ask bg-white px-4 py-3">
				<span class="amount w-28 text-3xl">{rupees(a.amount_paise)}</span>
				<span class="min-w-0 flex-1">
					<span class="block font-medium">{a.payee_vpa}</span>
					<span class="block text-sm text-slate">{a.purpose || 'No purpose given'} · asked by {a.agent_id}</span>
				</span>
				<span class="text-sm text-slate">Expires at {until(a.expires_at)}</span>
			</li>
		{/each}
	</ul>
{/if}
