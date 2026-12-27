<script lang="ts">
	import '../app.css';
	import { page } from '$app/state';
	import SignIn from '#lib/components/SignIn.svelte';
	import { feed } from '#lib/feed.svelte.js';
	import { isSandbox, PAGES, session } from '#lib/session.svelte.js';
	import { onMount } from 'svelte';
	import type { LayoutProps } from './$types';

	let { children }: LayoutProps = $props();
	onMount(() => {
		session.restore();
		return () => feed.stop();
	});
	// The feed runs while someone is signed in, whichever page is open.
	$effect(() => {
		const c = session.client;
		if (c) feed.start(c);
		else feed.stop();
	});

	const nav = $derived([
		...(isSandbox(session.user?.id) ? [{ href: '/demo', label: 'Try the agent' }] : []),
		{ href: '/', label: 'Live feed' },
		{ href: '/approvals', label: 'Approvals' },
		{ href: '/mandates', label: 'Mandates' },
		{ href: '/agents', label: 'Agents' },
		{ href: '/ledger', label: 'Ledger' }
	]);
	const current = (href: string) => (href === '/' ? page.url.pathname === '/' : page.url.pathname.startsWith(href));
	const host = (url: string) => {
		try {
			return new URL(url).host;
		} catch {
			return url;
		}
	};
</script>

{#if !session.ready}
	<p class="grid min-h-screen place-items-center text-slate" role="status">Opening Piegen…</p>
{:else if !session.user}
	<SignIn />
{:else}
	<div class="min-h-screen md:grid md:grid-cols-[14rem_minmax(0,1fr)]">
		<a class="sr-only focus:not-sr-only focus:absolute focus:z-10 focus:bg-white focus:p-2" href="#content">Skip to content</a>
		<aside class="on-ink bg-ink text-paper md:sticky md:top-0 md:flex md:h-screen md:overflow-auto md:flex-col">
			<div class="flex items-center justify-between px-5 py-4 md:block md:py-6">
				<a href="/" class="flex items-center gap-2 text-2xl font-semibold tracking-tight"><img class="rounded-full bg-paper p-1" width="32" height="32" src="/favicon.svg" alt="" />Piegen</a>
				<button class="text-sm text-paper/70 underline-offset-4 hover:underline md:hidden" onclick={() => session.signOut()}>
					Sign out
				</button>
			</div>
			<nav aria-label="Main" class="px-3 pb-3 md:flex-1 md:pb-0">
				<ul class="flex flex-wrap gap-1 md:flex-col md:flex-nowrap">
					{#each nav as item}
						<li>
							<a href={item.href} aria-current={current(item.href) ? 'page' : undefined}
								class="block rounded-md px-3 py-2 whitespace-nowrap text-paper/75 hover:bg-ink-soft hover:text-paper
								aria-[current=page]:bg-[#ffd450] aria-[current=page]:font-semibold aria-[current=page]:text-ink">
								{item.label}
								{#if item.href === '/approvals' && feed.waiting > 0}
									<span class="ml-1 rounded-full bg-ask px-1.5 text-xs font-semibold text-white">{feed.waiting}</span>
								{/if}
							</a>
						</li>
					{/each}
				</ul>
			</nav>
			<div class="hidden [overflow-wrap:anywhere] border-t border-paper/15 px-5 py-5 text-sm md:block">
				<p class="font-medium">{session.user.name}</p>
				<p class="text-paper/60">{session.user.id}</p>
				<p class="mt-1 truncate text-paper/60" title={session.user.gateway}>{host(session.user.gateway)}</p>
				<button class="mt-3 text-paper/80 underline-offset-4 hover:underline" onclick={() => session.signOut()}>Sign out</button>
			</div>
		</aside>
		<main id="content" tabindex="-1" class="min-w-0 px-5 py-8 sm:px-10 md:py-12">
			<div class="mx-auto max-w-5xl">
				{#if isSandbox(session.user?.id)}
					<p class="mb-8 rounded-xl border border-line bg-white px-4 py-3 text-sm text-slate">
						<strong class="text-ink">Sandbox</strong> · Simulated payments · {#if PAGES}Saved in this browser · {/if}<span class="whitespace-nowrap">Resets at 3 am IST</span>
					</p>
				{/if}
				{@render children()}
			</div>
		</main>
	</div>
{/if}
