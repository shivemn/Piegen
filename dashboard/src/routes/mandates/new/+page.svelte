<script lang="ts">
	import MandatePreview from '#lib/components/MandatePreview.svelte';
	import { vpa, validRupees } from '#lib/simulation.js';
	import { beforeNavigate, goto } from '$app/navigation';
	import type { Agent } from '#lib/api.js';
	import { signingText, signMandate, type MandateTerms } from '#lib/mandate.js';
	import { rupees } from '#lib/money.js';
	import { session, isSandbox, PAGES } from '#lib/session.svelte.js';

	const CATEGORIES = ['groceries', 'pharmacy', 'electronics', 'marketplace'];

	let agents = $state<Agent[]>([]);
	let agentId = $state('');
	let purpose = $state('Weekly groceries');
	let total = $state(2000);
	let perPayment = $state(800);
	let askAbove = $state(500);
	let payeesText = $state('grocer@okaxis, dairy@ybl');
	let categories = $state<string[]>([]);
	let days = $state(7);
	let showSigned = $state(false);
	let busy = $state(false);
	let error = $state('');

	$effect(() => {
		session.client?.agents().then((a) => {
			agents = a.filter((x) => x.status === 'active');
			if (!agentId && agents[0]) agentId = agents[0].id;
		}).catch((e) => (error = e.message));
	});

	const id = 'man_' + Array.from(crypto.getRandomValues(new Uint8Array(6)), (b) => b.toString(36).padStart(2, '0')).join('').slice(0, 10);
	const start = new Date();
	const payees = $derived(payeesText.split(/[\s,]+/).map((p) => p.trim()).filter(Boolean));
	const terms = $derived<MandateTerms>({
		id, version: 1, agent_id: agentId, purpose: purpose.trim(),
		total_cap_paise: Math.round(total * 100), per_txn_cap_paise: Math.round(perPayment * 100),
		approval_threshold_paise: Math.round(askAbove * 100), allowed_payees: payees, allowed_categories: categories,
		valid_from: start, valid_until: new Date(start.getTime() + days * 86_400_000)
	});
	const problems = $derived(
		[
			!agentId && 'Choose an agent.',
			![total, perPayment, askAbove].every(validRupees) &&
				'Use amounts with at most two decimal places.',
			!terms.purpose && 'Say what the mandate is for.',
			!(total > 0) && 'The total must be more than ₹0.',
			!(perPayment > 0 && perPayment <= total) && 'One payment can be at most the total.',
			!(askAbove > 0 && askAbove <= perPayment) && 'The amount you approve yourself can be at most one payment.',
			payees.length + categories.length === 0 && 'Allow at least one payee or kind of shop.',
			...payees.filter((p) => !vpa.test(p)).map((p) => `${p} isn't a UPI ID (name@bank).`),
			!(Number.isInteger(days) && days >= 1 && days <= 90) && 'A mandate lasts 1 to 90 days.'
		].filter(Boolean) as string[]
	);
	const until = $derived(terms.valid_until.toLocaleDateString('en-IN', { weekday: 'short', day: 'numeric', month: 'short' }));

	// An in-flight save may finish after the user has gone to another page.
	let navigation = 0;
	beforeNavigate(() => { navigation++; });

	async function create(ev: SubmitEvent) {
		ev.preventDefault();
		if (busy || problems.length || !session.client || !session.user) return;
		busy = true;
		error = '';
		try {
			const started = navigation;
			const client = session.client;
			const body = await signMandate(client.signingKey, session.user.id, terms);
			if (client !== session.client) return;
			await client.saveMandate(body);
			if (started === navigation && client === session.client) await goto('/mandates');
		} catch (e) {
			error = (e as Error).message;
		} finally {
			busy = false;
		}
	}
	const toggle = (c: string) => (categories = categories.includes(c) ? categories.filter((x) => x !== c) : [...categories, c]);
</script>

<a href="/mandates" class="text-sm text-slate underline-offset-4 hover:underline">Mandates</a>
<h1 class="title mt-2 text-4xl">New mandate</h1>
<p class="mt-3 max-w-xl text-slate">Decide what one agent may spend. {#if PAGES && isSandbox(session.user?.id)}Your browser signs and saves this example. The three demo checkouts still use the starter mandate.{:else}You sign the terms with your key. The gateway holds the agent to them.{/if}</p>

<div class="mt-8 grid gap-8 lg:grid-cols-[minmax(0,1fr)_20rem]">
	<div class="space-y-6">
		<form id="mandate" class="space-y-6" onsubmit={create} inert={busy} aria-busy={busy}>
			<label class="block">
				<span class="font-medium">Agent</span>
				<select class="mt-1.5 w-full rounded-md border border-line bg-white px-3 py-2.5" bind:value={agentId} required>
					{#each agents as a}<option value={a.id}>{a.name} ({a.id})</option>{/each}
				</select>
			</label>
			<label class="block">
				<span class="font-medium">What it's for</span>
				<input class="mt-1.5 w-full rounded-md border border-line bg-white px-3 py-2.5" bind:value={purpose} maxlength="140" required />
			</label>
			<fieldset class="grid gap-4 sm:grid-cols-3">
				<legend class="sr-only">Limits</legend>
				<label class="block">
					<span class="font-medium">In total, ₹</span>
					<input class="mt-1.5 w-full rounded-md border border-line bg-white px-3 py-2.5" type="number" min="0.01" step="0.01" bind:value={total} />
				</label>
				<label class="block">
					<span class="font-medium">One payment, ₹</span>
					<input class="mt-1.5 w-full rounded-md border border-line bg-white px-3 py-2.5" type="number" min="0.01" step="0.01" bind:value={perPayment} />
				</label>
				<label class="block">
					<span class="font-medium">Ask me above, ₹</span>
					<input class="mt-1.5 w-full rounded-md border border-line bg-white px-3 py-2.5" type="number" min="0.01" step="0.01" bind:value={askAbove} />
				</label>
			</fieldset>
			<label class="block">
				<span class="font-medium">Who it may pay</span>
				<input class="mt-1.5 w-full rounded-md border border-line bg-white px-3 py-2.5" bind:value={payeesText} spellcheck="false" />
				<span class="mt-1.5 block text-sm text-slate">UPI IDs, separated by commas.</span>
			</label>
			<fieldset>
				<legend class="font-medium">Or any shop of these kinds</legend>
				<div class="mt-2 flex flex-wrap gap-2">
					{#each CATEGORIES as c}
						<label class="flex items-center gap-2 rounded-md border border-line bg-white px-3 py-1.5">
							<input type="checkbox" checked={categories.includes(c)} onchange={() => toggle(c)} />{c}
						</label>
					{/each}
				</div>
				<span class="mt-1.5 block text-sm text-slate">A shop's kind comes from its bank registration, never from the agent.</span>
			</fieldset>
			<label class="block max-w-40">
				<span class="font-medium">For how many days</span>
				<input class="mt-1.5 w-full rounded-md border border-line bg-white px-3 py-2.5" type="number" min="1" max="90" bind:value={days} />
			</label>
		</form>
		<MandatePreview {terms} categories={CATEGORIES} valid={!problems.length} />
	</div>

	<aside class="self-start border-l-4 border-ink bg-white px-5 py-5 lg:sticky lg:top-8">
		<h2 class="font-semibold">You're signing</h2>
		<p class="mt-2 leading-relaxed">
			<b>{agentId || 'The agent'}</b> may spend up to <span class="amount text-2xl">{rupees(terms.total_cap_paise)}</span> on
			{terms.purpose ? terms.purpose.toLowerCase() : '…'}, at most {rupees(terms.per_txn_cap_paise)} at a time, until {until}.
			You'll be asked about anything over {rupees(terms.approval_threshold_paise)}.
		</p>
		{#if problems.length}
			<ul class="mt-4 space-y-1 text-sm text-deny">{#each problems as p}<li>{p}</li>{/each}</ul>
		{/if}
		{#if error}<p class="mt-4 text-sm text-deny" role="alert">{error}</p>{/if}
		<button form="mandate" class="mt-5 w-full rounded-md bg-ink px-4 py-3 font-semibold text-paper hover:bg-ink-soft disabled:opacity-50"
			disabled={busy || problems.length > 0}>{busy ? 'Signing…' : 'Sign and create'}</button>
		<button type="button" class="mt-3 text-sm text-slate underline-offset-4 hover:underline" onclick={() => (showSigned = !showSigned)}
			aria-expanded={showSigned}>{showSigned ? 'Hide' : 'Show'} the exact text you sign</button>
		{#if showSigned && session.user}
			<pre class="mt-2 max-h-56 overflow-auto rounded bg-paper p-3 text-xs leading-relaxed whitespace-pre-wrap break-all">{signingText(session.user.id, terms)}</pre>
		{/if}
	</aside>
</div>
