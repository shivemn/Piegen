<script lang="ts">
	import type { Agent } from '#lib/api.js';
	import { session } from '#lib/session.svelte.js';

	let items = $state<Agent[] | null>(null);
	let error = $state('');
	$effect(() => {
		session.client
			?.agents()
			.then((a) => (items = a))
			.catch((e) => (error = e.message));
	});
	const statusText: Record<string, string> = { active: 'Active', suspended: 'Suspended', revoked: 'Revoked' };
	const tone: Record<string, string> = { active: 'border-allow', suspended: 'border-ask', revoked: 'border-deny' };
</script>

<h1 class="title text-4xl">Agents</h1>
<p class="mt-3 max-w-xl text-slate">The AI agents that can ask to pay on your behalf.</p>

{#if error}
	<p class="mt-8 border-l-4 border-deny bg-white px-4 py-3 text-deny" role="alert">{error}</p>
{:else if items === null}
	<p class="mt-8 text-slate">Loading…</p>
{:else if items.length === 0}
	<p class="mt-8 border-l-4 border-line bg-white px-4 py-4">No agents yet. Register one with <code>piegen-demo</code>.</p>
{:else}
	<ul class="mt-8 space-y-3">
		{#each items as a (a.id)}
			<li>
				<a href="/agents/{a.id}" class="flex flex-wrap items-baseline justify-between gap-4 border-l-4 {tone[a.status] ?? 'border-line'} bg-white px-5 py-4 hover:bg-white/70">
					<span><span class="block text-lg font-semibold">{a.name}</span><span class="text-sm text-slate">{a.id}</span></span>
					<span class="text-sm">{statusText[a.status] ?? a.status}</span>
				</a>
			</li>
		{/each}
	</ul>
{/if}
