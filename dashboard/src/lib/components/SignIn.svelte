<script lang="ts">
	import { goto } from '$app/navigation';
	import { ApiError } from '#lib/api.js';
	import Preview from './Preview.svelte';
	import { DEFAULT_GATEWAY, DEMO, PAGES, session } from '#lib/session.svelte.js';
	import { KeyFormatError } from '#lib/signing.js';

	let gateway = $state(DEFAULT_GATEWAY);
	let userId = $state('');
	let seed = $state('');
	let busy = $state(false);
	let error = $state('');

	let showLogin = $state(!DEMO);
	let login = $state<HTMLFormElement>();
	function openLogin() {
		showLogin = true;
		requestAnimationFrame(() => login?.querySelector('input')?.focus());
	}

	function explain(e: unknown): string {
		if (e instanceof Error && (e.name === 'GatewayError' || e.name === 'MandateError')) return e.message;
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
				PAGES ? 'Could not start the sandbox. Use a current browser with storage enabled and reload.'
				: e instanceof ApiError && e.code === 'rate_limited'
					? 'Lots of demos have started from your network in the last hour. Try again later.'
					: e instanceof DOMException && e.name === 'TimeoutError'
						? 'Setup timed out. Wait a moment, then try again.'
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
			await goto('/');
		} catch (e) {
			error = explain(e);
		} finally {
			seed = '';
			busy = false;
		}
	}
</script>

<div class="landing">
	<header>
		<a href="/" class="brand"><img src="/favicon.svg" width="36" height="36" alt=""/>Piegen</a>
		<nav aria-label="Site">
			<a href="https://github.com/shivemn/Piegen" class="hidden sm:inline">GitHub ↗</a>
			<button class="login" onclick={openLogin} disabled={starting}>Sign in</button>
		</nav>
	</header>
	{#if session.notice}<p class="mt-5 text-ask" role="status">{session.notice}</p>{/if}
	<main>
		<div>
			{#if !showLogin}
				<p class="eyebrow"><span></span> UPI payment sandbox</p>
				<h1 class="title">Give your AI agent<br/>a <em>budget.</em><br/>Keep control.</h1>
				<p class="intro">Set who your agent can pay, how much it can spend and when it has to ask. Watch Piegen stop a hidden payment request at checkout.</p>
				<button class="primary" onclick={tryDemo} disabled={starting}>
					{starting ? 'Setting up your sandbox…' : 'Start the demo'} <span aria-hidden="true">→</span>
				</button>
				<p class="text-sm mt-4 text-slate" role="status">{PAGES ? 'Free simulation. Saved in this browser until sign-out or 3 am IST.' : starting ? 'A cold start can take up to a minute.' : 'No sign-up. No real money. Resets at 3 am IST.'}</p>
				{#if demoError}<p class="mt-4 text-deny" role="alert">{demoError}</p>{/if}
			{:else}
				<form bind:this={login} onsubmit={submit} class="max-w-md">
					{#if DEMO}<button type="button" class="mb-6 font-semibold underline" onclick={() => { showLogin = false; seed = ''; error = ''; }} disabled={busy}>← Back to demo</button>{/if}
					<h1 class="title text-5xl">Sign in to Piegen</h1>
					<p class="mt-3 text-slate">Manage agent spending with your gateway credentials. Use only a gateway you trust.</p>
					<label>User ID<input bind:value={userId} placeholder="usr_demo" autocomplete="username" required spellcheck="false" /></label>
					<label>Private key<input type="password" bind:value={seed} autocomplete="off" required spellcheck="false" aria-describedby="key-help" /></label>
					<p id="key-help" class="mt-1.5 text-sm text-slate">Use the private seed from piegen-keygen. Your key stays in this browser until you sign out.</p>
					<label>Gateway<input bind:value={gateway} type="url" placeholder="https://your-gateway.example" required spellcheck="false" /></label>
					{#if error}<p class="mt-4 text-deny" role="alert">{error}</p>{/if}
					<button class="primary w-full" disabled={busy}>{busy ? 'Signing in…' : 'Sign in'} <span aria-hidden="true">→</span></button>
				</form>
			{/if}
		</div>
		<Preview />
	</main>
	<footer>
		<div><strong>01 / Set the rules</strong><p>Sign a ₹2,000 grocery budget for Kirana Mart, the dairy and registered grocers.</p></div>
		<div><strong>02 / Run the agent</strong><p>Try a hidden request or a normal order. Each payment is capped at ₹800.</p></div>
		<div><strong>03 / Review the result</strong><p>Review orders above ₹500, approve a hold or undo a payment.</p></div>
	</footer>
</div>

<style>
	.landing {max-width:78rem;margin:auto;padding:0 clamp(1.1rem,5vw,4.5rem) 2rem}
	header,nav,.brand,.primary,.eyebrow {display:flex;align-items:center}
	header {justify-content:space-between;padding:1.35rem 0;border-bottom:1px solid var(--color-line)}
	.brand {gap:.5rem;font-weight:720;font-size:1.7rem;letter-spacing:-.045em}
	nav {gap:1.7rem;font-weight:550}
	.login {border:1px solid;border-radius:2rem;padding:.5rem 1.3rem}
	.login:hover {background:white}
	main {display:grid;grid-template-columns:1.08fr 1fr;align-items:center;gap:clamp(2rem,6vw,6rem);padding:clamp(3rem,7vw,6rem) 0}
	.eyebrow {gap:.55rem;font-size:.8rem;font-weight:640;letter-spacing:.1em;text-transform:uppercase}
	.eyebrow span {width:.7rem;height:.7rem;border-radius:50%;background:#ffd450;border:1px solid}
	.eyebrow + h1 {font-size:clamp(3.35rem,5.6vw,5.35rem);letter-spacing:-.035em;line-height:1.01;margin:1.35rem 0}
	em {font-style:normal;background:linear-gradient(transparent 66%,#ffda60 66% 84%,transparent 84%)}
	.intro {font-size:1.17rem;line-height:1.48;max-width:27rem;color:var(--color-slate)}
	.primary {justify-content:space-between;gap:2rem;border-radius:2rem;padding:.85rem 1.55rem;background:#ffd450;font-size:1.1rem;font-weight:650;margin-top:1.8rem}
	.primary:hover {background:#ffc62c}
	.primary span {font-size:1.55rem;line-height:1}
	label {display:block;font-weight:560;margin-top:1.1rem}
	input {display:block;border:1px solid #89968e;border-radius:.6rem;background:white;padding:.65rem .8rem;width:100%;margin-top:.25rem;font-weight:400}
	footer {display:grid;grid-template-columns:repeat(3,1fr);gap:2.5rem;border-top:1px solid var(--color-line);padding-top:1.7rem}
	footer p {color:var(--color-slate);margin-top:.35rem}
	@media(max-width:820px){main,footer {grid-template-columns:1fr}main {padding:2.5rem 0} footer {gap:1.2rem}.landing {max-width:36rem}}
</style>
