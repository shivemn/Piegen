<script lang="ts">
	import Verdict from '#lib/components/Verdict.svelte';
	import { feed } from '#lib/feed.svelte.js';
	import { rupees } from '#lib/money.js';
	import { reason } from '#lib/reasons.js';

	let filter = $state('');
	let search = $state('');
	const visible = $derived(feed.rows.filter((r) =>
		(!filter || r.verdict === filter) &&
		[r.payee, r.id, r.agent, r.purpose].some((field) => field?.toLowerCase().includes(search.trim().toLowerCase()))
	));

	const rule: Record<string, string> = { allow: 'border-allow', require_approval: 'border-ask', deny: 'border-deny' };
	const stateText: Record<string, string> = {
		authorised: 'Paying', submitted: 'Paying', pending_check: 'Checking with the bank', settled: 'Paid',
		pending_approval: 'Waiting for you', denied: 'Not paid', failed: 'The bank declined it', expired: 'Expired unanswered',
		reversed: 'Refunded'
	};
	const time = (ms: number) => new Date(ms).toLocaleTimeString('en-IN', { hour: 'numeric', minute: '2-digit', second: '2-digit' });
	const ms = (v: number) => (v < 10 ? v.toFixed(1) : Math.round(v).toString());
</script>

<div class="flex flex-wrap items-end justify-between gap-4">
	<div>
		<h1 class="title text-4xl">Live feed</h1>
		<p class="mt-3 max-w-xl text-slate">Every payment your agents ask for, the moment the gateway decides it.</p>
	</div>
	<p class="flex items-center gap-2 text-sm text-slate" role="status" aria-live="polite">
		<span class="size-2.5 rounded-full {feed.status === 'live' ? 'bg-allow' : feed.status === 'reconnecting' ? 'bg-ask' : 'bg-line'}"></span>
		{feed.status === 'live' ? 'Live' : feed.status === 'reconnecting' ? 'Reconnecting…' : 'Connecting…'}
	</p>
</div>

{#each feed.notices.slice(0, 3) as n (n.id)}
	<p class="mt-6 border-l-4 border-ink bg-white px-4 py-2.5">{n.text}</p>
{/each}

{#if feed.rows.length === 0}
	<p class="mt-8 border-l-4 border-line bg-white px-4 py-4">
		{feed.status === 'live' ? 'No payments yet. When one of your agents asks to pay, it appears here.' : 'Connecting to the gateway…'}
	</p>
{:else}
	<div class="mt-6 flex flex-wrap items-center gap-3">
		<input type="search" class="min-w-0 w-full sm:w-auto sm:flex-1 rounded-lg border border-line bg-white px-4 py-2" aria-label="Search recent payments" placeholder="Find a payee, agent or payment" bind:value={search}/>
		<select aria-label="Decision" class="min-w-0 max-w-full rounded-lg border border-line bg-white px-3 py-2" bind:value={filter}>
			<option value="">All decisions</option>
			<option value="allow">Allowed</option>
			<option value="require_approval">Asked for approval</option>
			<option value="deny">Denied</option>
		</select>
		<span class="text-sm text-slate" role="status">{visible.length} of {feed.rows.length} recent</span>
	</div>
	{#if !visible.length}<p class="mt-4">No matching payments. <button class="underline" onclick={() => {filter = ''; search = '';}}>Clear filters</button></p>{/if}
	<ol class="mt-5 space-y-2.5" aria-label="Decisions, newest first">
		{#each visible as r (r.id)}
			<li class="grid grid-cols-[minmax(0,1fr)] gap-x-5 gap-y-1 border-l-4 {rule[r.verdict] ?? 'border-line'} bg-white px-4 py-3
				sm:grid-cols-[7.5rem_minmax(0,1fr)_auto] {r.fresh ? 'arrive' : ''}" data-intent={r.id}>
				<span class="amount pt-0.5 text-[2rem]">{rupees(r.paise)}</span>
				<span class="min-w-0">
					<span class="block truncate font-medium">{r.payee || r.id}</span>
					<span class="block truncate text-sm text-slate">{r.purpose ? `${r.purpose}, for ${r.agent}` : `For ${r.agent}`}</span>
					{#if r.reasons.length}
						<span class="mt-1 block text-sm">{r.reasons.map(reason).join('. ')}.</span>
					{/if}
				</span>
				<span class="text-sm sm:col-start-3 sm:row-start-1 sm:text-right">
					<Verdict verdict={r.verdict} />{#if r.latencyMs !== undefined}<span class="ml-1 text-slate">in {ms(r.latencyMs)} ms</span>{/if}
					{#if r.state === 'pending_approval'}<a href="/approvals" class="block font-semibold underline">Review payment →</a>{/if}
					<span class="block text-slate">{stateText[r.state] ?? r.state}</span>
					{#if r.decidedAt !== undefined}
						<span class="block text-slate" title="Time from the decision to this screen">
							{time(r.decidedAt)}{#if r.shownAfterMs !== undefined}, shown in {Math.round(r.shownAfterMs)} ms{/if}
						</span>
					{/if}
				</span>
				<details class="mt-1 min-w-0 text-sm sm:col-span-3">
					<summary class="cursor-pointer font-medium text-slate hover:text-ink">Payment timeline</summary>
					<ol class="my-3 ml-1 border-l border-line">
						{#each r.steps as step, index}
							<li class="relative py-1 pl-4">
								<span class="absolute top-3 -left-1 size-2 rounded-full bg-ink"></span>
								{step.label}
								{#if index === 0 && r.decidedAt !== undefined}
									<time class="ml-1 text-slate" datetime={new Date(r.decidedAt).toISOString()}>{new Date(r.decidedAt).toLocaleString('en-IN')}</time>
								{/if}
							</li>
						{/each}
					</ol>
					<p class="break-all text-xs text-slate">Recent events for {r.id}</p>
					<a href="/agents/{encodeURIComponent(r.agent)}" class="mt-2 inline-block underline underline-offset-4">View agent and payments</a>
				</details>
			</li>
		{/each}
	</ol>
{/if}

<style>
	/* The one moment of motion: a new decision slides in so the eye finds it. */
	.arrive {
		animation: arrive 320ms ease-out;
	}
	@keyframes arrive {
		from {
			opacity: 0;
			transform: translateY(-6px);
		}
	}
</style>
