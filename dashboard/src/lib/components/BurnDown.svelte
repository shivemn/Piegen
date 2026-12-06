<script lang="ts">
	// Remaining budget over the mandate's life, against an even pace to zero.
	import { burndown } from '#lib/burndown.js';
	import { rupees } from '#lib/money.js';
	import type { Payment } from '#lib/api.js';

	let { cap, from, until, payments }: { cap: number; from: string; until: string; payments: Payment[] } = $props();

	const W = 640, H = 220, L = 64, R = 16, T = 14, B = 30;
	const t0 = $derived(Date.parse(from));
	const t1 = $derived(Date.parse(until));
	const pts = $derived(burndown(cap, t0, t1, Date.now(), payments));
	const x = (t: number) => L + ((t - t0) / (t1 - t0)) * (W - L - R);
	const y = (v: number) => T + (1 - v / cap) * (H - T - B);
	const step = $derived(pts.map((p, i) => (i === 0 ? `M${x(p.t)},${y(p.left)}` : `H${x(p.t)}V${y(p.left)}`)).join(''));
	const last = $derived(pts.at(-1)!);
	const day = (t: number) => new Date(t).toLocaleDateString('en-IN', { day: 'numeric', month: 'short' });
	const when = (t: number) => new Date(t).toLocaleString('en-IN', { day: 'numeric', month: 'short', hour: 'numeric', minute: '2-digit' });

	let hover = $state<number | null>(null);
	function move(ev: PointerEvent) {
		const svg = ev.currentTarget as SVGSVGElement;
		const r = svg.getBoundingClientRect();
		const px = ((ev.clientX - r.left) / r.width) * W;
		if (px < L || px > x(last.t) + 4) return (hover = null);
		const t = t0 + ((px - L) / (W - L - R)) * (t1 - t0);
		let i = 0;
		while (i + 1 < pts.length && pts[i + 1]!.t <= t) i++;
		hover = i;
	}
	const hp = $derived(hover === null ? null : pts[hover]!);
</script>

<figure>
	<figcaption class="font-semibold">Left to spend</figcaption>
	<div class="relative mt-2">
		<svg viewBox="0 0 {W} {H}" class="w-full touch-none select-none" role="img" onpointermove={move} onpointerleave={() => (hover = null)}
			aria-label="Left to spend: {rupees(last.left)} of {rupees(cap)}, after {pts.length - 2} payments.">
			{#each [0, 0.5, 1] as f}
				<line x1={L} x2={W - R} y1={y(cap * f)} y2={y(cap * f)} class="stroke-line" stroke-width="1" />
				<text x={L - 8} y={y(cap * f) + 4} text-anchor="end" class="fill-slate text-[12px]">{rupees(cap * f)}</text>
			{/each}
			<text x={L} y={H - 8} class="fill-slate text-[12px]">{day(t0)}</text>
			<text x={W - R} y={H - 8} text-anchor="end" class="fill-slate text-[12px]">{day(t1)}</text>
			<!-- an even pace from the cap to nothing at the end -->
			<line x1={x(t0)} y1={y(cap)} x2={x(t1)} y2={y(0)} class="stroke-slate" stroke-width="1.5" stroke-dasharray="4 5" />
			<path d={step} fill="none" class="stroke-ink" stroke-width="2" stroke-linejoin="round" stroke-linecap="round" />
			<circle cx={x(last.t)} cy={y(last.left)} r="4.5" class="fill-ink stroke-white" stroke-width="2" />
			{#if hp}
				<line x1={x(hp.t)} x2={x(hp.t)} y1={T} y2={H - B} class="stroke-ink/40" stroke-width="1" />
				<circle cx={x(hp.t)} cy={y(hp.left)} r="5" class="fill-white stroke-ink" stroke-width="2" />
			{/if}
		</svg>
		{#if hp}
			<div class="pointer-events-none absolute top-0 rounded-md border border-line bg-white px-3 py-2 text-sm shadow-sm"
				style:left="clamp(0px, calc({(x(hp.t) / W) * 100}% - 6rem), calc(100% - 12rem))" style:width="12rem">
				<p class="text-slate">{when(hp.t)}</p>
				<p><span class="font-semibold">{rupees(hp.left)}</span> left</p>
				{#if hp.payment}<p class="text-slate">after {rupees(hp.payment.paise)} to {hp.payment.payee}</p>{/if}
			</div>
		{/if}
	</div>
	<p class="mt-1 text-sm text-slate">
		<span class="font-semibold text-ink">{rupees(last.left)}</span> left now. The dashed line is an even pace to {rupees(0)} on {day(t1)}.
	</p>
</figure>
