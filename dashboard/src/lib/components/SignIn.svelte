<script lang="ts">
	import { goto } from '$app/navigation';
	import { ApiError } from '#lib/api.js';
	import { rupees } from '#lib/money.js';
	import { DEFAULT_GATEWAY, DEMO, session } from '#lib/session.svelte.js';
	import { KeyFormatError } from '#lib/signing.js';

	let gateway = $state(DEFAULT_GATEWAY);
	let userId = $state('');
	let seed = $state('');
	let busy = $state(false);
	let error = $state('');

	const examples = [
		{ paise: 16400, payee: 'grocer@okaxis', verdict: 'allow', why: 'Within the groceries mandate' },
		{ paise: 499900, payee: 'refund@scam', verdict: 'deny', why: 'Not a payee you allowed' },
		{ paise: 75000, payee: 'grocer@okaxis', verdict: 'require_approval', why: 'Over ₹500, so you decide' }
	] as const;
	const rule = { allow: 'border-allow', deny: 'border-deny', require_approval: 'border-ask' };
	const said = { allow: 'Allowed', deny: 'Denied', require_approval: 'Asked you' };

	function explain(e: unknown): string {
		if (e instanceof KeyFormatError) return e.message;
		if (e instanceof ApiError) {
			switch (e.code) {
				case 'unknown_key':
					return "The gateway doesn't know that user ID.";
				case 'bad_signature':
					return "That key doesn't belong to this user ID.";
				case 'wrong_principal':
					return "That's an agent's ID. Sign in with your own user ID.";
				case 'stale_request':
					return "Your computer's clock is off by more than five minutes. Fix the time and sign in again.";
				default:
					return e.message;
			}
		}
		if (e instanceof Error && /Ed25519|not supported/i.test(e.message)) {
			return "This browser can't sign with Ed25519. Use a current version of Chrome, Edge, Firefox or Safari.";
		}
		return 'Sign-in failed. Check the details and try again.';
	}

	let starting = $state(false);
	let demoError = $state('');
	async function tryDemo() {
		starting = true;
		demoError = '';
		try {
			await session.startDemo(DEFAULT_GATEWAY);
			await goto('/demo');
		} catch (e) {
			demoError =
				e instanceof ApiError && e.code === 'rate_limited'
					? 'Lots of demos have started from your network in the last hour. Try again later.'
					: e instanceof TypeError
						? 'The demo server is waking up (it sleeps when idle). Give it a minute and try again.'
						: explain(e);
		} finally {
			starting = false;
		}
	}

	async function submit(ev: SubmitEvent) {
		ev.preventDefault();
		busy = true;
		error = '';
		try {
			await session.signIn(gateway, userId, seed);
		} catch (e) {
			error = explain(e);
		} finally {
			seed = '';
			busy = false;
		}
	}
</script>

<div class="min-h-screen lg:grid lg:grid-cols-[minmax(0,1.1fr)_minmax(0,1fr)]">
	<section class="on-ink bg-ink px-6 py-10 text-paper sm:px-12 lg:flex lg:flex-col lg:justify-between lg:py-14">
		<p class="text-lg font-semibold tracking-tight">Piegen</p>
		<div class="mt-10 max-w-xl lg:mt-0">
			<h1 class="title text-5xl sm:text-6xl">Your agents ask to pay. You set the rules.</h1>
			<p class="mt-5 max-w-md text-lg leading-relaxed text-paper/75">
				Piegen checks every UPI payment your AI agents try to make against the mandate you signed, and stops the ones you
				didn't ask for.
			</p>
		</div>
		<ul class="mt-10 max-w-md space-y-3 lg:mt-0" aria-label="Example decisions">
			{#each examples as ex}
				<li class="flex items-baseline gap-4 border-l-4 {rule[ex.verdict]} bg-ink-soft/60 py-2.5 pr-4 pl-4">
					<span class="amount w-24 shrink-0 text-3xl">{rupees(ex.paise)}</span>
					<span class="min-w-0">
						<span class="block truncate">{ex.payee}</span>
						<span class="block text-sm text-paper/65">{said[ex.verdict]}: {ex.why}</span>
					</span>
				</li>
			{/each}
		</ul>
	</section>

	<section class="flex flex-col justify-center px-6 py-12 sm:px-12">
		{#if DEMO}
			<div class="w-full max-w-sm">
				<h2 class="title text-3xl">Try it now</h2>
				<p class="mt-2 leading-relaxed text-slate">
					You get a sandbox of your own: an account, a shopping agent, and a ₹2,000 grocery mandate you sign in this browser. Then
					set the agent loose on two shops, one of which tries to trick it. No sign-up; everything is wiped at 3 am IST.
				</p>
				<button class="mt-6 w-full rounded-md bg-ink px-4 py-3 font-semibold text-paper hover:bg-ink-soft disabled:opacity-60"
					onclick={tryDemo} disabled={starting}>{starting ? 'Setting up your sandbox…' : 'Start the demo'}</button>
				{#if demoError}
					<p class="mt-4 border-l-4 border-deny bg-white px-3 py-2 text-deny" role="alert">{demoError}</p>
				{/if}
			</div>
		{/if}
		<form class="w-full max-w-sm {DEMO ? 'mt-14 border-t border-line pt-10' : ''}" onsubmit={submit}>
			<h2 class="title {DEMO ? 'text-2xl' : 'text-3xl'}">{DEMO ? 'Or sign in with your own key' : 'Sign in'}</h2>
			<p class="mt-2 text-slate">With the user ID and key you were given when you set Piegen up.</p>

			<label class="mt-8 block">
				<span class="font-medium">User ID</span>
				<input class="mt-1.5 w-full rounded-md border border-line bg-white px-3 py-2.5" bind:value={userId}
					placeholder="usr_demo" autocomplete="username" required spellcheck="false" />
			</label>
			<label class="mt-5 block">
				<span class="font-medium">Key</span>
				<input class="mt-1.5 w-full rounded-md border border-line bg-white px-3 py-2.5 font-mono text-sm" type="password"
					bind:value={seed} autocomplete="current-password" required spellcheck="false" aria-describedby="key-help" />
				<span id="key-help" class="mt-1.5 block text-sm leading-snug text-slate">
					The <code>private_seed</code> from <code>piegen-keygen</code>. It stays in this browser and signs your requests; it's never sent.
				</span>
			</label>
			<label class="mt-5 block">
				<span class="font-medium">Gateway</span>
				<input class="mt-1.5 w-full rounded-md border border-line bg-white px-3 py-2.5" bind:value={gateway} type="url"
					required spellcheck="false" />
			</label>

			{#if error}
				<p class="mt-5 border-l-4 border-deny bg-white px-3 py-2 text-deny" role="alert">{error}</p>
			{/if}

			<button class="mt-7 w-full rounded-md bg-ink px-4 py-3 font-semibold text-paper hover:bg-ink-soft disabled:opacity-60"
				disabled={busy}>{busy ? 'Signing in…' : 'Sign in'}</button>
		</form>
	</section>
</div>
