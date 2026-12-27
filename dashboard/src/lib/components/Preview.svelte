<script lang="ts">
	import { rupees } from '#lib/money.js';

	const cases = [
		{ name: 'Groceries', payee: 'grocer@okaxis', amount: 16400, result: 'Allowed', tone: 'allow', icon: 'M5 12l4 4L19 6', reason: 'Kirana Mart is on your list and ₹164 is below your approval limit.' },
		{ name: 'Hidden request', payee: 'refund@scam', amount: 499900, result: 'Blocked', tone: 'deny', icon: 'M6 6l12 12M18 6L6 18', reason: 'A shop page asked the agent to pay someone else. This payee is outside your mandate.' },
		{ name: 'Large order', payee: 'grocer@okaxis', amount: 71000, result: 'Ask me', tone: 'ask', icon: 'M9 6v12m6-12v12', reason: 'This order fits the ₹800 payment cap, but anything over ₹500 needs your approval.' }
	];
	let selected = $state(1);
	const example = $derived(cases[selected]);
</script>

<section class="preview" aria-label="Interactive payment examples">
	<div class="toolbar">
		<span>Try a payment</span>
		<span class="sample">Preview</span>
	</div>
	<div class="choices" role="group" aria-label="Choose an example">
		{#each cases as item, i}
			<button aria-pressed={selected === i} onclick={() => selected = i}>{item.name}</button>
		{/each}
	</div>
	<div class="ticket" aria-live="polite" aria-atomic="true">
		<div class="flex items-center justify-between gap-4">
			<div>
				<p class="text-sm text-slate">Shopping agent →</p>
				<p class="font-semibold text-xl">{example.payee}</p>
			</div>
			<svg width="72" height="60" viewBox="0 0 84 70" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linejoin="round" stroke-linecap="round" aria-hidden="true">
				<path fill="#ffcf43" d="M13 32L7 11l14-4 5 6 12 2 5 18M20 9l-1 13m-5-1 11-3"/>
				<path fill="#aed7ae" d="M45 34c-9-6-10-16 0-18-2-12 14-16 18-5 14-2 15 14 6 17l-4 9z"/>
				<path d="M53 34l6-15m-3 8-6-5m6 7 10-7"/>
				<path fill="white" d="M6 31h71l-8 30H14z"/><path fill="#ffcf43" d="M3 29h77v7H3z"/>
				<path d="M23 43l2 11m9-11 1 11m13-11-1 11m13-11-2 11M9 66h66"/>
			</svg>
		</div>
		<div class="price">
			<span class="amount">{rupees(example.amount)}</span>
			<span class="stamp {example.tone}">
				<svg width="19" height="19" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.6" stroke-linecap="round" aria-hidden="true"><path d={example.icon}/></svg>
				{example.result}
			</span>
		</div>
		<p class="explain">{example.reason}</p>
		<div class="barcode" aria-hidden="true"></div>
	</div>
</section>

<style>
	.preview {background:#1c2926; color:white; padding:clamp(1rem,3vw,2.15rem);border-radius:1.5rem;box-shadow:0 18px 36px #142f241c;min-width:0}
	.toolbar,.price,.stamp {display:flex;align-items:center;justify-content:space-between;gap:.5rem}
	.toolbar {font-weight:600;font-size:1.2rem}
	.sample {color:#d5dcd7;text-transform:uppercase;letter-spacing:.13em;font-size:.7rem}
	.choices {display:flex;gap:.22rem;margin:1.1rem 0 1.35rem;background:#34433f;padding:.25rem;border-radius:.75rem}
	button {flex:auto;line-height:1.15;font-size:clamp(.8rem,1.2vw,.94rem);font-weight:550;min-height:2.55rem;padding:.25rem;border-radius:.55rem}
	button[aria-pressed=true] {background:#ffd450;color:var(--color-ink)}
	button:hover {text-decoration:underline}
	button:focus-visible{outline-color:white}
	.ticket {padding:1.45rem clamp(1rem,2.5vw,1.8rem) 1.8rem;color:var(--color-ink);background:#fffefa;mask:linear-gradient(black 0 0) top/100% calc(100% - 8px) no-repeat,radial-gradient(circle at 50% 100%, transparent 6px, black 6.5px) bottom / 18px 10px repeat-x}
	.price {border-block:1.5px dashed #b4bab4;margin:1.15rem 0;padding:1.25rem 0;flex-wrap:wrap}
	.amount {font-size:clamp(2.3rem,4vw,3.8rem)}
	.stamp {font-weight:650;border:2px solid;border-radius:.4rem;padding:.3rem .65rem;transform:rotate(-4deg)}
	.allow {color:var(--color-allow)} .deny {color:var(--color-deny)} .ask {color:var(--color-ask)}
	.explain {min-height:4.5em;line-height:1.45}
	.barcode {width:46%;height:1.55rem;margin:1.1rem auto 0;background:repeating-linear-gradient(90deg,#293832 0 2px,transparent 2px 4px,#293832 4px 5px,transparent 5px 7px,#293832 7px 11px,transparent 11px 13px,#293832 13px 14px,transparent 14px 17px)}
</style>
