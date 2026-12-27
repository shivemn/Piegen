import { readFile, writeFile } from 'node:fs/promises';
import { execFileSync } from 'node:child_process';
import ts from 'typescript';

const pages = process.env.CF_PAGES === '1' || process.env.PIEGEN_PAGES === '1';
if (pages) {
	// Ignore the old gateway even if legacy variables remain in Pages settings.
	process.env.VITE_PIEGEN_PAGES = 'on';
	process.env.VITE_PIEGEN_DEMO = 'on';
	process.env.VITE_PIEGEN_GATEWAY_URL = '';
}

// Run the full Vite CLI so SvelteKit builds both environments and the SPA fallback.
execFileSync(process.execPath, ['node_modules/vite/bin/vite.js', 'build'], { stdio: 'inherit' });
await readFile('build/index.html', 'utf8');
if (pages) {
	const source = await readFile('src/lib/pages/worker.ts', 'utf8');
	const { outputText } = ts.transpileModule(source, {
		compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 }
	});
	await writeFile('build/_worker.js', outputText);
	await writeFile('build/_routes.json', JSON.stringify({ version: 1, include: ['/sandbox/*'], exclude: [] }));
}
