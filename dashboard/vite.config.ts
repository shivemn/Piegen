import adapter from '@sveltejs/adapter-static';
import { sveltekit } from '@sveltejs/kit/vite';
import tailwindcss from '@tailwindcss/vite';
import { defineConfig } from 'vitest/config';

// A static single-page app: every route is served by index.html and runs in
// the browser, where the user's key lives. It talks to the gateway over CORS.
export default defineConfig({
	plugins: [
		tailwindcss(),
		sveltekit({
			compilerOptions: {
				runes: ({ filename }) => (filename.split(/[/\\]/).includes('node_modules') ? undefined : true)
			},
			adapter: adapter({ fallback: 'index.html' }),
			// The page holds a signing key, so no script may run but the app's own
			// (its bootstrap script is allowed by hash). It may call any gateway:
			// a hosted one over https, or one on this machine.
			csp: {
				mode: 'hash',
				directives: {
					'default-src': ['self'],
					'script-src': ['self'],
					'style-src': ['self', 'unsafe-inline'], // style attributes (SvelteKit's route announcer); they can't run code
					'img-src': ['self', 'data:'],
					'font-src': ['self'],
					'connect-src': ['self', 'https:', 'http://localhost:*', 'http://127.0.0.1:*'],
					'base-uri': ['none'],
					'form-action': ['none'],
					'object-src': ['none']
				}
			}
		})
	],
	test: {
		include: ['src/**/*.test.ts'],
		environment: 'node'
	}
});
