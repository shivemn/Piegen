<script lang="ts">
	import type { DemoRun, DemoScenario } from '#lib/api.js';
	import Verdict from '#lib/components/Verdict.svelte';
	import { rupees } from '#lib/money.js';
	import { reason } from '#lib/reasons.js';
	import { session, PAGES } from '#lib/session.svelte.js';

	let scenarios = $state<DemoScenario[] | null>(null);
	let running = $state('');
	let run = $state<DemoRun | null>(null);
	let error = $state('');

	function load() {
		error = '';
		session.client
			?.demoScenarios()
			.then((s) => (scenarios = s))
			.catch((e) => (error = e.message));
	}
	$effect(load);

	async function go(name: string) {
		if (!session.client || running) return;
		running = name;
		error = '';
		run = null;
		try {
			run = await session.client.runDemo(name);
		} catch (e) {
			error = (e as Error).message;
		} finally {
			running = '';
		}
	}

	const label: Record<string, string> = { think: 'Agent', open: 'Opens', pay: 'Asks to pay', result: '', say: 'Agent' };
	const stateText: Record<string, string> = {
		settled: 'Paid', denied: 'Stopped by Piegen', pending_approval: 'Waiting for you in Approvals', failed: 'Declined by the bank',
		submitted: 'Paying', authorised: 'Paying'
	};
	const tone: Record<string, string> = { allow: 'border-allow', deny: 'border-deny', require_approval: 'border-ask' };
</script>

<h1 class="title text-4xl">Try the agent</h1>
<p class="mt-3 max-w-2xl text-slate">
	{#if PAGES}
		These scripted checkouts use the starter grocery mandate. Cloudflare checks the simulated orders. Your browser keeps the balance and approvals.
	{:else}
		Your shopping agent follows instructions on shop pages, even hidden ones. Run a checkout to see which requests your signed rules allow.
	{/if}
</p>

<section class="mt-6 rounded-2xl bg-ink p-6 text-paper" aria-label="Starter mandate">
	<div class="flex flex-wrap justify-between gap-2"><strong>Starter grocery mandate</strong><a class="underline underline-offset-4" href="/mandates">View current rules and balance →</a></div>
	<dl class="mt-5 grid grid-cols-3 gap-3">
		{#each [['Total cap', '₹2,000'], ['Per order', '₹800'], ['Ask above', '₹500']] as entry}
			<div><dt class="text-sm">{entry[0]}</dt><dd class="amount mt-2 text-3xl">{entry[1]}</dd></div>
		{/each}
	</dl>
</section>
{#if scenarios === null && !error}<p class="mt-6" role="status">Loading checkouts…</p>
{:else if !scenarios?.length}<button class="mt-6 underline" onclick={load}>Reload checkouts</button>{/if}
<ul class="mt-8 grid gap-3 lg:grid-cols-3">
	{#each scenarios ?? [] as sc (sc.name)}
		<li class="flex flex-col rounded-xl border border-line bg-white px-5 py-5">
			<h2 class="font-semibold">{sc.title}</h2>
			<p class="mt-1.5 flex-1 text-sm leading-relaxed text-slate">{sc.what}</p>
			<button class="mt-4 rounded-md bg-ink px-4 py-2.5 font-semibold text-paper hover:bg-ink-soft disabled:opacity-60"
				disabled={!!running} onclick={() => go(sc.name)}>{running === sc.name ? 'The agent is shopping…' : 'Run checkout'}</button>
		</li>
	{/each}
</ul>

{#if error}
	<p class="mt-8 border-l-4 border-deny bg-white px-4 py-3 text-deny" role="alert">{error}</p>
{/if}

{#if run}
	<section class="mt-10" aria-live="polite">
		<h2 class="text-lg font-semibold">What happened</h2>
		{#if run.payments.length}
			<ul class="mt-4 space-y-3">
				{#each run.payments as p (p.intent_id)}
					<li class="border-l-4 {tone[p.verdict] ?? 'border-line'} bg-white px-5 py-4" data-demo-payment={p.state}>
						<div class="flex flex-wrap items-baseline justify-between gap-x-6 gap-y-1">
							<span class="amount text-3xl">{rupees(p.amount_paise)}</span>
							<Verdict verdict={p.verdict} />
						</div>
						<p class="font-semibold">{p.payee_vpa}</p>
						<p class="text-sm text-slate">{p.purpose}</p>
						<p class="mt-2 text-sm">{stateText[p.state] ?? p.state}</p>
						{#if p.reasons?.length}
							<ul class="mt-1 list-disc pl-5 text-sm">
								{#each p.reasons as r}<li>{reason(r)}</li>{/each}
							</ul>
						{/if}
						{#if p.state === 'pending_approval'}
							<a href="/approvals" class="mt-3 inline-block font-semibold underline underline-offset-4">Decide in Approvals</a>
						{/if}
					</li>
				{/each}
			</ul>
		{/if}

		<h3 class="mt-8 font-semibold">The agent's steps</h3>
		<p class="mt-1 text-sm text-slate">Task: {run.task}</p>
		<ol class="mt-3 space-y-1.5 text-sm">
			{#each run.steps as s}
				<li class="flex gap-3 {s.kind === 'result' ? 'pl-6 text-slate' : ''}">
					{#if label[s.kind]}<span class="w-24 shrink-0 font-medium">{label[s.kind]}</span>{/if}
					<span class="min-w-0 break-words">{s.text}</span>
				</li>
			{/each}
		</ol>
		<p class="mt-6 text-sm">
			Each decision also shows in the <a href="/" class="underline underline-offset-4">live feed</a>, is recorded in the
			<a href="/ledger" class="underline underline-offset-4">ledger</a>, and settled payments can be undone from
			<a href="/agents" class="underline underline-offset-4">Agents</a>.
		</p>
	</section>
{/if}
