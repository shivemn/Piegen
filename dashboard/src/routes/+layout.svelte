<script lang="ts">
	import '../app.css';
	import { page } from '$app/state';
	import SignIn from '#lib/components/SignIn.svelte';
	import { feed } from '#lib/feed.svelte.js';
	import { isSandbox, session } from '#lib/session.svelte.js';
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
	<div class="min-h-screen bg-ink"></div>
{:else if !session.user}
	<SignIn />
{:else}
	<div class="min-h-screen md:grid md:grid-cols-[14rem_minmax(0,1fr)]">
		<aside class="on-ink bg-ink text-paper md:sticky md:top-0 md:flex md:h-screen md:flex-col">
			<div class="flex items-center justify-between px-5 py-4 md:block md:py-6">
				<a href="/" class="text-lg font-semibold tracking-tight">Piegen</a>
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
								aria-[current=page]:bg-paper aria-[current=page]:font-semibold aria-[current=page]:text-ink">
								{item.label}
								{#if item.href === '/approvals' && feed.waiting > 0}
									<span class="ml-1 rounded-full bg-ask px-1.5 text-xs font-semibold text-white">{feed.waiting}</span>
								{/if}
							</a>
						</li>
					{/each}
				</ul>
			</nav>
			<div class="hidden border-t border-paper/15 px-5 py-5 text-sm md:block">
				<p class="font-medium">{session.user.name}</p>
				<p class="text-paper/60">{session.user.id}</p>
				<p class="mt-1 truncate text-paper/60" title={session.user.gateway}>{host(session.user.gateway)}</p>
				<button class="mt-3 text-paper/80 underline-offset-4 hover:underline" onclick={() => session.signOut()}>Sign out</button>
			</div>
		</aside>
		<main class="min-w-0 px-5 py-8 sm:px-10 md:py-12">
			<div class="max-w-4xl">
				{#if isSandbox(session.user?.id)}
					<p class="mb-8 text-sm text-slate">
						Demo sandbox. Payments are simulated, nothing real moves, and everything is wiped at 3 am IST.
					</p>
				{/if}
				{@render children()}
			</div>
		</main>
	</div>
{/if}
