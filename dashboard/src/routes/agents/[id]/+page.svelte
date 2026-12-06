<script lang="ts">
	import { page } from '$app/state';
	import type { Agent, ContainSummary, Mandate, Payment } from '#lib/api.js';
	import Budget from '#lib/components/Budget.svelte';
	import BurnDown from '#lib/components/BurnDown.svelte';
	import { rupees } from '#lib/money.js';
	import { session } from '#lib/session.svelte.js';

	let agent = $state<Agent | null>(null);
	let mandates = $state<Mandate[]>([]);
	let payments = $state<Record<string, Payment[]>>({});
	let error = $state('');

	// undo, per payment
	let asking = $state(''); // the payment whose undo is being confirmed
	let undoing = $state('');
	let undoNote = $state<Record<string, string>>({});

	// the kill switch
	let arming = $state(false);
	let containing = $state(false);
	let contained = $state<ContainSummary | null>(null);
	let containError = $state('');

	const id = $derived(page.params.id ?? '');

	async function load() {
		const c = session.client;
		if (!c || !id) return;
		try {
			const [as, ms] = await Promise.all([c.agents(), c.mandates()]);
			agent = as.find((a) => a.id === id) ?? null;
			mandates = ms.filter((m) => m.agent_id === id);
			const all = await Promise.all(mandates.map((m) => c.payments(m.id)));
			payments = Object.fromEntries(mandates.map((m, i) => [m.id, all[i]!]));
			if (!agent) error = `There's no agent ${id} on your account.`;
		} catch (e) {
			error = (e as Error).message;
		}
	}
	$effect(() => {
		load();
	});

	async function undo(p: Payment) {
		if (!session.client) return;
		undoing = p.id;
		asking = '';
		try {
			const r = await session.client.undo(p.id);
			undoNote[p.id] = r.status === 'done' ? '' : 'Refund started; the bank is still confirming it.';
			await load();
		} catch (e) {
			undoNote[p.id] = (e as Error).message;
		} finally {
			undoing = '';
		}
	}

	async function contain() {
		if (!session.client || !agent) return;
		containing = true;
		containError = '';
		try {
			contained = await session.client.contain(agent.id);
			arming = false;
			await load();
		} catch (e) {
			containError = (e as Error).message;
		} finally {
			containing = false;
		}
	}

	async function reinstate() {
		if (!session.client || !agent) return;
		try {
			await session.client.reinstate(agent.id);
			await load();
		} catch (e) {
			error = (e as Error).message;
		}
	}

	const undoable = $derived(Object.values(payments).flat().filter((p) => p.undo?.possible));
	const undoableTotal = $derived(undoable.reduce((s, p) => s + p.amount_paise, 0));
	const stateText: Record<string, string> = {
		settled: 'Paid', denied: 'Denied', pending_approval: 'Waiting for you', failed: 'Declined by the bank', expired: 'Expired',
		reversed: 'Refunded', submitted: 'Paying', authorised: 'Paying', pending_check: 'Checking', received: 'Deciding'
	};
	const when = (iso: string) => new Date(iso).toLocaleString('en-IN', { day: 'numeric', month: 'short', hour: 'numeric', minute: '2-digit' });
	const n = (xs: string[] | null) => xs?.length ?? 0;
</script>

<a href="/agents" class="text-sm text-slate underline-offset-4 hover:underline">Agents</a>
{#if error}
	<p class="mt-6 border-l-4 border-deny bg-white px-4 py-3 text-deny" role="alert">{error}</p>
{/if}
{#if agent}
	<h1 class="title mt-2 text-4xl">{agent.name}</h1>
	<p class="mt-2 text-slate">
		{agent.id},
		{#if agent.status === 'active'}active{:else if agent.status === 'suspended'}<span class="font-medium text-ask">suspended</span> for asking
			for approval too often.
			<button class="font-medium text-ink underline underline-offset-4" onclick={reinstate}>Reinstate</button>
		{:else}<span class="font-medium text-deny">revoked</span>: it can no longer pay.{/if}
	</p>

	{#if contained}
		<section class="mt-8 border-l-4 border-deny bg-white px-5 py-4" aria-live="polite" data-contained>
			<h2 class="font-semibold">{contained.already_revoked ? 'Already stopped' : 'Stopped'}</h2>
			<ul class="mt-2 space-y-1 text-sm">
				<li>Its key is revoked, so it can't ask to pay again.</li>
				<li>{contained.approvals_cancelled} waiting {contained.approvals_cancelled === 1 ? 'approval' : 'approvals'} cancelled.</li>
				<li>{rupees(contained.recovered_paise)} refunded across {n(contained.reversed)} {n(contained.reversed) === 1 ? 'payment' : 'payments'}.</li>
				{#if n(contained.reversing)}<li>{n(contained.reversing)} more refunds are still being confirmed by the bank.</li>{/if}
				{#if contained.in_flight}<li>{contained.in_flight} payments were mid-flight; they're refunded once they settle.</li>{/if}
				{#if n(contained.failed)}<li class="text-deny">{n(contained.failed)} {n(contained.failed) === 1 ? 'refund' : 'refunds'} failed and need you. They still show Undo below, so you can try again.</li>{/if}
				{#if n(contained.irreversible)}<li>{n(contained.irreversible)} payments were past their undo window and stay paid.</li>{/if}
			</ul>
		</section>
	{/if}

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
					<thead class="text-slate">
						<tr><th class="py-1.5 font-medium">When</th><th class="font-medium">To</th><th class="text-right font-medium">Amount</th>
							<th class="pl-4 font-medium">Outcome</th><th><span class="sr-only">Undo</span></th></tr>
					</thead>
					<tbody>
						{#each [...(payments[m.id] ?? [])].reverse() as p (p.id)}
							<tr class="border-t border-line align-top" data-payment={p.id}>
								<td class="py-2 whitespace-nowrap text-slate">{when(p.created_at)}</td>
								<td class="truncate py-2">{p.payee_vpa}</td>
								<td class="py-2 text-right tabular-nums">{rupees(p.amount_paise)}</td>
								<td class="py-2 pl-4">
									{stateText[p.state] ?? p.state}
									{#if undoNote[p.id]}<span class="block text-slate">{undoNote[p.id]}</span>{/if}
								</td>
								<td class="py-1 pl-2 text-right whitespace-nowrap">
									{#if p.undo?.possible && asking !== p.id}
										<button class="rounded px-2 py-1 font-medium underline-offset-4 hover:underline disabled:opacity-60" disabled={undoing === p.id}
											title={p.undo.reversible_until ? `You can undo this until ${when(p.undo.reversible_until)}` : undefined}
											onclick={() => (asking = p.id)}>{undoing === p.id ? 'Refunding…' : 'Undo'}</button>
									{/if}
								</td>
							</tr>
							{#if asking === p.id}
								<tr data-confirm-undo={p.id}>
									<td colspan="5" class="bg-paper px-3 py-3">
										Refund {rupees(p.amount_paise)} from {p.payee_vpa} and give it back to this mandate's budget?
										<span class="mt-2 flex gap-3">
											<button class="rounded-md bg-ink px-3 py-1.5 font-semibold text-paper hover:bg-ink-soft" onclick={() => undo(p)}>Yes, refund it</button>
											<button class="rounded-md px-3 py-1.5 font-medium hover:underline" onclick={() => (asking = '')}>Keep the payment</button>
										</span>
									</td>
								</tr>
							{/if}
						{/each}
					</tbody>
				</table>
			{/if}
		</section>
	{/each}

	{#if agent.status !== 'revoked'}
		<section class="mt-10 border-l-4 border-deny bg-white px-5 py-5">
			<h2 class="text-lg font-semibold">Kill switch</h2>
			<p class="mt-1 max-w-2xl text-sm">
				If this agent is misbehaving, stop it. Its key is revoked at once, its waiting approvals are cancelled, and every payment still inside its undo
				window is refunded, newest first. You can't turn the agent back on; you'd register a new one.
			</p>
			{#if !arming}
				<button class="mt-4 rounded-md border border-deny px-4 py-2.5 font-semibold text-deny hover:bg-deny/5" onclick={() => (arming = true)}>
					Stop {agent.name}…
				</button>
			{:else}
				<div class="mt-4 rounded-md bg-paper px-4 py-4" role="group" aria-label="Confirm the kill switch">
					<p class="font-medium">
						Stop {agent.name} now{undoable.length ? ` and refund ${undoable.length} ${undoable.length === 1 ? 'payment' : 'payments'} (${rupees(undoableTotal)})` : ''}?
					</p>
					<div class="mt-3 flex flex-wrap gap-3">
						<button class="rounded-md bg-deny px-4 py-2.5 font-semibold text-white hover:bg-deny/90 disabled:opacity-60" disabled={containing}
							onclick={contain}>{containing ? 'Stopping…' : `Yes, stop ${agent.name}`}</button>
						<button class="rounded-md px-4 py-2.5 font-medium hover:underline" onclick={() => (arming = false)} disabled={containing}>Cancel</button>
					</div>
					{#if containError}<p class="mt-3 text-sm text-deny" role="alert">{containError}</p>{/if}
				</div>
			{/if}
		</section>
	{/if}
{:else if !error}
	<p class="mt-6 text-slate">Loading…</p>
{/if}
