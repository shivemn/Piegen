<script lang="ts">
	import type { LedgerCheck, LedgerRow } from '#lib/api.js';
	import { problem, withGaps } from '#lib/chain.js';
	import { rupees } from '#lib/money.js';
	import { PAGES, isSandbox, session } from '#lib/session.svelte.js';

	const PAGE = 50;
	let check = $state<LedgerCheck | null>(null);
	let busy = $state(false);
	let error = $state('');
	let rows = $state<LedgerRow[] | null>(null);
	let more = $state(false);
	let loadingMore = $state(false);
	let downloading = $state('');
	let receiptError = $state<Record<string, string>>({});

	async function load(before = 0) {
		const c = session.client;
		if (!c) return;
		try {
			const page = await c.ledger(before, PAGE);
			rows = before ? [...(rows ?? []), ...page] : page;
			more = page.length === PAGE;
		} catch (e) {
			error = (e as Error).message;
		}
	}
	$effect(() => {
		load();
	});

	async function verify() {
		busy = true;
		error = '';
		try {
			check = (await session.client?.verifyLedger()) ?? null;
			await load(); // recheck the rows on screen too
		} catch (e) {
			error = (e as Error).message;
		} finally {
			busy = false;
		}
	}

	async function older() {
		if (!rows?.length) return;
		loadingMore = true;
		await load(rows.at(-1)!.seq);
		loadingMore = false;
	}

	async function download(r: LedgerRow) {
		if (!session.client) return;
		downloading = r.intent_id;
		receiptError[r.intent_id] = '';
		try {
			const doc = await session.client.receipt(r.intent_id);
			const url = URL.createObjectURL(new Blob([JSON.stringify(doc, null, 2) + '\n'], { type: 'application/json' }));
			const a = Object.assign(document.createElement('a'), { href: url, download: `piegen-receipt-${r.intent_id}.json` });
			a.click();
			setTimeout(() => URL.revokeObjectURL(url), 1000);
		} catch (e) {
			receiptError[r.intent_id] = (e as Error).message;
		} finally {
			downloading = '';
		}
	}

	const items = $derived(withGaps(rows ?? []));
	const broken = $derived((rows ?? []).filter((r) => problem(r)).length);
	const eventText: Record<string, string> = { settled: 'Paid', denied: 'Denied', approved: 'Approved', failed: 'Declined by the bank', reversed: 'Refunded' };
	const when = (iso: string) =>
		new Date(iso).toLocaleString('en-IN', { day: 'numeric', month: 'short', hour: 'numeric', minute: '2-digit', second: '2-digit' });
	const short = (h: string) => `${h.slice(0, 8)}…${h.slice(-4)}`;
</script>

<h1 class="title text-4xl">Ledger</h1>
<p class="mt-3 max-w-xl text-slate">
	Each payment event links to the previous one. The check recalculates each hash and verifies the links between the available rows.
</p>

<button class="mt-8 rounded-md bg-ink px-4 py-2.5 font-semibold text-paper hover:bg-ink-soft disabled:opacity-60" onclick={verify}
	disabled={busy}>{busy ? 'Checking…' : 'Check the whole chain'}</button>

{#if error}
	<p class="mt-6 border-l-4 border-deny bg-white px-4 py-3 text-deny" role="alert">{error}</p>
{/if}
{#if check}
	<div class="mt-6 border-l-4 {check.ok ? 'border-allow' : 'border-deny'} bg-white px-4 py-4" role="status">
		{#if check.ok}
			<p class="font-semibold text-allow">The chain is intact.</p>
			<p class="mt-1 text-slate">
				{check.rows.toLocaleString('en-IN')} rows checked{check.head_hash ? `; the latest is #${check.head_seq}, hash ${short(check.head_hash)}` : '.'}
			</p>
		{:else}
			<p class="font-semibold text-deny">The chain is broken at row #{check.first_broken_seq}.</p>
			<p class="mt-1 text-slate">
				That row, or one before it, was changed after it was written.{(rows ?? []).some((r) => r.seq === check?.first_broken_seq)
					? ' It’s marked below.'
					: ' It isn’t one of your rows.'}
			</p>
		{/if}
	</div>
{/if}

<section class="mt-10">
	<div class="flex flex-wrap items-baseline justify-between gap-2">
		<h2 class="text-lg font-semibold">Your rows</h2>
		{#if rows}
			<p class="text-sm {broken ? 'font-medium text-deny' : 'text-slate'}">
				{broken ? `${broken} of ${rows.length} rows shown don't check out` : `All ${rows.length} rows shown check out`}
			</p>
		{/if}
	</div>
	{#if rows === null}
		<p class="mt-4 text-slate">Loading…</p>
	{:else if rows.length === 0}
		<p class="mt-4 border-l-4 border-line bg-white px-4 py-4">No payments of yours are in the ledger yet.</p>
	{:else}
		<ol class="mt-4 space-y-2">
			{#each items as it (it.kind === 'row' ? it.row.seq : `gap${it.from}`)}
				{#if it.kind === 'gap'}
					<li class="px-5 py-1 text-sm text-slate">
						{it.from === it.to ? `Row #${it.from} belongs` : `Rows #${it.from} to #${it.to} belong`} to other accounts.
					</li>
				{:else}
					{@const r = it.row}
					{@const p = problem(r)}
					<li class="border-l-4 {p ? 'border-deny' : 'border-line'} bg-white px-5 py-3" data-seq={r.seq} data-broken={p ? 'true' : undefined}>
						<div class="flex flex-wrap items-baseline gap-x-4 gap-y-1">
							<span class="w-14 text-sm font-semibold tabular-nums text-slate">#{r.seq}</span>
							<span class="font-semibold">{eventText[r.event] ?? r.event}</span>
							<span class="tabular-nums">{rupees(r.amount_paise)}</span>
							<span class="min-w-0 flex-1 truncate">to {r.payee_vpa}, by {r.agent_id}</span>
							<span class="text-sm text-slate">{when(r.created_at)}</span>
						</div>
						<div class="mt-1.5 flex flex-wrap items-center gap-x-4 gap-y-1 pl-[4.5rem] text-xs text-slate">
							<span title={r.prev_hash}>after <span class="font-mono">{short(r.prev_hash)}</span></span>
							<span title={r.hash}>hash <span class="font-mono {r.hash_ok ? '' : 'text-deny line-through'}">{short(r.hash)}</span></span>
							<button class="ml-auto text-sm font-medium text-ink underline-offset-4 hover:underline disabled:opacity-60"
								disabled={downloading === r.intent_id} onclick={() => download(r)}>
								{downloading === r.intent_id ? 'Preparing…' : 'Download receipt'}
							</button>
						</div>
						{#if p}<p class="mt-2 pl-[4.5rem] text-sm font-medium text-deny">{p}</p>{/if}
						{#if receiptError[r.intent_id]}<p class="mt-2 pl-[4.5rem] text-sm text-deny" role="alert">{receiptError[r.intent_id]}</p>{/if}
					</li>
				{/if}
			{/each}
		</ol>
		{#if more}
			<button class="mt-4 rounded-md border border-line bg-white px-4 py-2 font-medium hover:border-ink disabled:opacity-60" disabled={loadingMore}
				onclick={older}>{loadingMore ? 'Loading…' : 'Show older rows'}</button>
		{/if}
		<p class="mt-6 max-w-2xl text-sm text-slate">
			{#if PAGES && isSandbox(session.user?.id)}
				Your browser signs these simulated receipts with a temporary key. The included public key lets you check the file for changes. It cannot prove a real payment.
			{:else}
			A receipt is signed by the gateway and carries the payment's ledger rows. Anyone can check it offline with
			<code>scripts/verify_receipt.py</code> or <code>piegen-receipt</code> and the gateway's public key from <code>/v1/receipts/key</code>.
			{/if}
		</p>
	{/if}
</section>
