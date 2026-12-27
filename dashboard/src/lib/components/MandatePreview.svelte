<script lang="ts">
	import type { MandateTerms } from '../mandate.js';
	import { preview } from '../simulation.js';

	let { terms, categories, valid }: { terms: MandateTerms; categories: string[]; valid: boolean } = $props();
	let payee = $state('grocer@okaxis');
	let category = $state('');
	let amount = $state(164);
	let spent = $state(0);
	const result = $derived(valid ? preview(terms, payee, category, amount, spent) :
		{ result: 'Incomplete draft', why: 'Resolve the signing issues to test your limits.' });
	const colors: Record<string, string> = {
		'Within limits': 'text-allow', 'Needs approval': 'text-ask', Blocked: 'text-deny'
	};
	const field = 'mt-1.5 block w-full rounded-md border border-line bg-white px-3 py-2';
</script>

<section class="rounded-lg border border-line bg-white p-5" aria-labelledby="preview-title">
	<h2 id="preview-title" class="text-xl font-semibold">Test a payment</h2>
	<p class="mt-1 text-sm text-slate">Try your draft locally. Nothing is signed or sent.</p>
	<div class="mt-4 grid gap-3 sm:grid-cols-2">
		<label>Example UPI ID<input class={field} bind:value={payee} spellcheck="false" /></label>
		<label>Assumed shop type
			<select class={field} bind:value={category}>
				<option value="">Unknown</option>
				{#each categories as c}<option value={c}>{c}</option>{/each}
			</select>
		</label>
		<label>Purchase, ₹<input class={field} type="number" min="0.01" step="0.01" bind:value={amount} /></label>
		<label>Already spent, ₹<input class={field} type="number" min="0" step="0.01" bind:value={spent} /></label>
	</div>
	<div role="status" aria-atomic="true" class="mt-4 border-t border-line pt-3">
		<strong class={colors[result.result] ?? 'text-ink'}>{result.result}</strong>
		<p class="text-sm">{result.why}</p>
	</div>
	<p class="mt-3 text-sm text-slate">This checks draft limits only. The gateway also checks the registered shop, timing, live budget and risk.</p>
</section>
