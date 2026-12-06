<script lang="ts">
	import { page } from '$app/state';
	import type { Agent, Mandate, Payment } from '#lib/api.js';
	import Budget from '#lib/components/Budget.svelte';
	import BurnDown from '#lib/components/BurnDown.svelte';
	import { rupees } from '#lib/money.js';
	import { session } from '#lib/session.svelte.js';

	let agent = $state<Agent | null>(null);
	let mandates = $state<Mandate[]>([]);
	let payments = $state<Record<string, Payment[]>>({});
	let error = $state('');

	$effect(() => {
		const c = session.client;
		const id = page.params.id;
		if (!c || !id) return;
		Promise.all([c.agents(), c.mandates()])
			.then(async ([as, ms]) => {
				agent = as.find((a) => a.id === id) ?? null;
				mandates = ms.filter((m) => m.agent_id === id);
				const all = await Promise.all(mandates.map((m) => c.payments(m.id)));
				payments = Object.fromEntries(mandates.map((m, i) => [m.id, all[i]!]));
			})
			.catch((e) => (error = e.message));
	});
	const stateText: Record<string, string> = {
		settled: 'Paid', denied: 'Denied', pending_approval: 'Waiting for you', failed: 'Declined by the bank', expired: 'Expired',
		reversed: 'Refunded', submitted: 'Paying', authorised: 'Paying', pending_check: 'Checking', received: 'Deciding'
	};
	const when = (iso: string) => new Date(iso).toLocaleString('en-IN', { day: 'numeric', month: 'short', hour: 'numeric', minute: '2-digit' });
</script>

<a href="/agents" class="text-sm text-slate underline-offset-4 hover:underline">Agents</a>
{#if error}
	<p class="mt-6 border-l-4 border-deny bg-white px-4 py-3 text-deny" role="alert">{error}</p>
{:else if agent}
	<h1 class="title mt-2 text-4xl">{agent.name}</h1>
	<p class="mt-2 text-slate">{agent.id}, {agent.status === 'active' ? 'active' : agent.status}</p>

	{#if mandates.length === 0}
		<p class="mt-8 border-l-4 border-line bg-white px-4 py-4">This agent has no mandates. <a class="underline" href="/mandates/new">Create one</a>.</p>
	{/if}
	{#each mandates as m (m.id)}
		<section class="mt-8 border-l-4 {m.usable ? 'border-ink' : 'border-line'} bg-white px-5 py-5">
			<h2 class="text-lg font-semibold">{m.purpose}</h2>
			<p class="text-sm text-slate">{m.id} v{m.version}{m.usable ? '' : ', no longer usable'}</p>
			<div class="mt-4 max-w-md"><Budget cap={m.total_cap_paise} spent={m.spent_paise} held={m.held_paise} /></div>
			<div class="mt-6"><BurnDown cap={m.total_cap_paise} from={m.valid_from} until={m.valid_until} payments={payments[m.id] ?? []} /></div>
			{#if (payments[m.id] ?? []).length}
				<table class="mt-6 w-full text-left text-sm">
					<caption class="sr-only">Payments under {m.id}</caption>
					<thead class="text-slate"><tr><th class="py-1.5 font-medium">When</th><th class="font-medium">To</th><th class="text-right font-medium">Amount</th><th class="pl-4 font-medium">Outcome</th></tr></thead>
					<tbody>
						{#each [...(payments[m.id] ?? [])].reverse() as p (p.id)}
							<tr class="border-t border-line">
								<td class="py-1.5 whitespace-nowrap text-slate">{when(p.created_at)}</td>
								<td class="truncate">{p.payee_vpa}</td>
								<td class="text-right tabular-nums">{rupees(p.amount_paise)}</td>
								<td class="pl-4">{stateText[p.state] ?? p.state}</td>
							</tr>
						{/each}
					</tbody>
				</table>
			{/if}
		</section>
	{/each}
{:else if !error}
	<p class="mt-6 text-slate">Loading…</p>
{/if}
