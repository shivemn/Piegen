<script lang="ts">
	import type { LedgerCheck } from '#lib/api.js';
	import { session } from '#lib/session.svelte.js';

	let check = $state<LedgerCheck | null>(null);
	let busy = $state(false);
	let error = $state('');

	async function verify() {
		busy = true;
		error = '';
		try {
			check = (await session.client?.verifyLedger()) ?? null;
		} catch (e) {
			error = (e as Error).message;
		} finally {
			busy = false;
		}
	}
</script>

<h1 class="title text-4xl">Ledger</h1>
<p class="mt-3 max-w-xl text-slate">
	Every payment event is chained to the one before it by a hash, so an edited or deleted row breaks the chain.
</p>

<button class="mt-8 rounded-md bg-ink px-4 py-2.5 font-semibold text-paper hover:bg-ink-soft disabled:opacity-60" onclick={verify}
	disabled={busy}>{busy ? 'Checking…' : 'Check the chain'}</button>

{#if error}
	<p class="mt-6 border-l-4 border-deny bg-white px-4 py-3 text-deny" role="alert">{error}</p>
{:else if check}
	<div class="mt-6 border-l-4 {check.ok ? 'border-allow' : 'border-deny'} bg-white px-4 py-4" role="status">
		{#if check.ok}
			<p class="font-semibold text-allow">The chain is intact.</p>
			<p class="mt-1 text-slate">
				{check.rows.toLocaleString('en-IN')} rows checked{check.head_hash ? `; the latest is #${check.head_seq}, hash ${check.head_hash.slice(0, 12)}…` : '.'}
			</p>
		{:else}
			<p class="font-semibold text-deny">The chain is broken at row #{check.first_broken_seq}.</p>
			<p class="mt-1 text-slate">That row, or one before it, was changed after it was written.</p>
		{/if}
	</div>
{/if}
