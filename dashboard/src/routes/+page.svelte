<script lang="ts">
	import Verdict from '#lib/components/Verdict.svelte';
	import { feed } from '#lib/feed.svelte.js';
	import { rupees } from '#lib/money.js';
	import { reason } from '#lib/reasons.js';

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
	<ol class="mt-8 space-y-2.5" aria-label="Decisions, newest first">
		{#each feed.rows as r (r.id)}
			<li class="grid grid-cols-[6.5rem_minmax(0,1fr)] gap-x-5 gap-y-1 border-l-4 {rule[r.verdict] ?? 'border-line'} bg-white px-4 py-3
				sm:grid-cols-[7.5rem_minmax(0,1fr)_auto] {r.fresh ? 'arrive' : ''}" data-intent={r.id}>
				<span class="amount pt-0.5 text-[2rem]">{rupees(r.paise)}</span>
				<span class="min-w-0">
					<span class="block truncate font-medium">{r.payee || r.id}</span>
					<span class="block truncate text-sm text-slate">{r.purpose ? `${r.purpose}, for ${r.agent}` : `For ${r.agent}`}</span>
					{#if r.reasons.length}
						<span class="mt-1 block text-sm">{r.reasons.map(reason).join('. ')}.</span>
					{/if}
				</span>
				<span class="col-start-2 text-sm sm:col-start-3 sm:row-start-1 sm:text-right">
					<Verdict verdict={r.verdict} />{#if r.latencyMs !== undefined}<span class="text-slate"> in {ms(r.latencyMs)} ms</span>{/if}
					<span class="block text-slate">{stateText[r.state] ?? r.state}</span>
					{#if r.decidedAt !== undefined}
						<span class="block text-slate" title="Time from the decision to this screen">
							{time(r.decidedAt)}{#if r.shownAfterMs !== undefined}, shown in {Math.round(r.shownAfterMs)} ms{/if}
						</span>
					{/if}
				</span>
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
