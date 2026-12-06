<script lang="ts">
	// What's left of a mandate: one bar, spent then held then free.
	import { rupees } from '#lib/money.js';
	let { cap, spent, held }: { cap: number; spent: number; held: number } = $props();
	const pct = (v: number) => `${Math.min(100, (v / cap) * 100)}%`;
	const left = $derived(Math.max(0, cap - spent - held));
</script>

<div>
	<div class="flex h-2.5 overflow-hidden rounded-full bg-paper" role="img"
		aria-label="{rupees(spent)} spent, {rupees(held)} held, {rupees(left)} left of {rupees(cap)}">
		<span class="bg-ink" style:width={pct(spent)}></span>
		{#if held > 0}<span class="ml-0.5 bg-ask" style:width={pct(held)}></span>{/if}
	</div>
	<p class="mt-1.5 text-sm text-slate">
		<span class="font-semibold text-ink">{rupees(left)}</span> left of {rupees(cap)}: {rupees(spent)} spent{#if held > 0}, {rupees(held)} waiting{/if}
	</p>
</div>
