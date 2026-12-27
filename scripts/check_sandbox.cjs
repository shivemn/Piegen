// Opt-in acceptance test for the public simulator. See docs/sandbox-check.md.
const { chromium } = require('playwright-core');
const assert = require('node:assert/strict');
const { randomInt } = require('node:crypto');
const fs = require('node:fs/promises');
const path = require('node:path');

async function check(browser) {
	const site = 'https://piegen.pages.dev';
	const gateway = 'https://piegen-gateway.onrender.com';
	const page = await browser.newPage({ viewport: { width: 1440, height: 950 } });
	page.setDefaultTimeout(100_000);
	const errors = [];
	page.on('pageerror', e => errors.push(e.name));
	const button = name => page.getByRole('button', { name, exact: true }).first();
	const link = name => page.getByRole('link', { name, exact: true }).first().click();
	const see = text => page.getByText(text, { exact: true }).first().waitFor();
	async function capture(name) {
		await page.evaluate(() => document.fonts.ready);
		assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1), name);
		if (process.env.PIEGEN_REVIEW_DIR) {
			await page.screenshot({ path: path.join(process.env.PIEGEN_REVIEW_DIR, 'Live-' + name + '.png'), fullPage: true });
		}
	}

	await page.goto(site);
	await see('Blocked');
	await capture('Piegen-desktop');
	await button('Groceries').click();
	await see('Allowed');
	await button('Large order').click();
	await see('Ask me');
	await button('Hidden request').click();
	await page.setViewportSize({ width: 375, height: 812 });
	await capture('Piegen-mobile');
	await button('Sign in').click();
	await page.getByLabel('User ID').waitFor();
	await button('← Back to demo').click();
	await page.getByText('Start the demo').first().click();
	await button('Run checkout').waitFor();
	await see('Sandbox');
	assert.ok((await page.locator('body').innerText()).includes('Simulated payments'));
	await capture('Sandbox-mobile');
	await page.setViewportSize({ width: 1440, height: 950 });
	const run = page.getByRole('button', { name: 'Run checkout' });
	await run.first().click();
	await page.getByText('What happened').waitFor();
	await run.nth(1).click();
	await page.locator('[data-demo-payment="denied"]').first().waitFor();
	await run.nth(2).click();
	await page.locator('[data-demo-payment="pending_approval"]').first().waitFor();
	await page.getByText('Decide in Approvals').first().click();
	await page.locator('[data-approval]').filter({ hasText: '₹164' }).getByRole('button', { name: 'Deny' }).click();
	await page.getByText(/Denied ₹164/).waitFor();
	const pin = String(randomInt(1000, 10000));
	await page.locator('summary').click();
	await page.getByLabel('New PIN', { exact: true }).fill(pin);
	await page.getByLabel('Repeat new PIN').fill(pin);
	await button('Save PIN').click();
	await see('Approval PIN saved.');
	await button('Approve ₹710').click();
	await page.getByText(/Approved ₹710/).waitFor();
	await page.reload();
	await page.getByRole('heading', { name: 'Approvals' }).waitFor();
	page.setDefaultTimeout(30_000);
	console.log('Passed checkout, blocked request, denial, approval, PIN and session restore');

	await link('Live feed');
	const search = page.getByRole('searchbox');
	await search.fill('refund@scam');
	await page.locator('[data-intent]').filter({ hasText: '₹4,999' }).waitFor();
	await search.fill('');
	const row = page.locator('[data-intent]').filter({ hasText: '₹710' }).first();
	await row.locator('summary').click();
	await row.getByText('Approval granted').waitFor();
	await row.getByText('Payment settled').waitFor();
	await page.setViewportSize({ width: 375, height: 812 });
	assert.ok(await search.evaluate(input => input.clientWidth >= 260), 'Mobile feed search is too narrow');
	await search.fill('grocer@okaxis');
	await row.getByText('Payment settled').waitFor();
	await search.fill('');
	await capture('Timeline-mobile');
	await page.setViewportSize({ width: 1440, height: 950 });
	await row.getByRole('link', { name: 'View agent and payments' }).click();
	await page.locator('tr').filter({ hasText: '₹710' }).getByRole('button', { name: 'Undo' }).click();
	await button('Yes, refund it').click();
	await see('Refunded');
	await link('Live feed');
	await row.locator('summary').click();
	await row.getByText('Payment refunded').waitFor();
	await capture('Refund');
	console.log('Passed feed search, settlement, refund and timeline');

	await link('Mandates');
	await link('New mandate');
	await see('Within limits');
	const endpoint = gateway + '/v1/mandates';
	let posts = 0;
	page.on('request', req => {
		if (req.method() === 'POST' && req.url() === endpoint) posts++;
	});
	const amount = page.getByLabel('Purchase, ₹');
	await amount.fill('500.01');
	await see('Needs approval');
	await amount.press('Enter');
	await capture('Preview');
	await amount.fill('800.01');
	await see('Blocked');
	await amount.fill('164');
	await page.getByLabel('Already spent').fill('1900');
	await page.getByText(/Only ₹100 remains/).waitFor();
	await page.setViewportSize({ width: 375, height: 812 });
	await capture('Preview-mobile');
	await page.setViewportSize({ width: 1440, height: 950 });
	await page.getByLabel('Already spent').fill('0');
	await page.getByLabel('Example UPI ID').fill('other@ybl');
	await page.getByText(/Neither the payee/).waitFor();
	await page.getByLabel('Assumed shop type').selectOption('groceries');
	await page.getByRole('checkbox', { name: 'groceries' }).check();
	await see('Within limits');
	assert.equal(posts, 0);
	await page.getByLabel("What it's for").fill('Sandbox preview test');
	await page.getByLabel('Ask me above').fill('500.01');

	// Hold only this demo user's save response until Ledger has opened.
	// The browser still sends a single signed request to the real sandbox.
	let release;
	const opened = new Promise(resolve => { release = resolve; });
	await page.route(endpoint, async route => {
		if (route.request().method() !== 'POST') return route.continue();
		const response = await route.fetch({ maxRedirects: 0 });
		await opened;
		await route.fulfill({ response });
	});
	const saved = page.waitForResponse(r => r.url() === endpoint && r.request().method() === 'POST');
	const sent = page.waitForRequest(r => r.url() === endpoint && r.method() === 'POST');
	await button('Sign and create').click();
	await sent;
	await link('Ledger');
	await page.getByRole('heading', { name: 'Ledger' }).waitFor();
	release();
	assert.ok((await saved).ok());
	assert.equal(posts, 1);
	await page.getByText('Check the whole chain').click();
	await page.getByText(/chain is intact/i).first().waitFor();
	assert.equal(new URL(page.url()).pathname, '/ledger');
	await capture('Piegen-ledger');
	const [download] = await Promise.all([page.waitForEvent('download'), button('Download receipt').click()]);
	const doc = JSON.parse(await fs.readFile(await download.path(), 'utf8'));
	assert.equal(doc.receipt.version, 'piegen.receipt.v1');
	assert.ok(doc.signature && doc.receipt.ledger.length);
	if (process.env.PIEGEN_RECEIPT_FILE) await download.saveAs(process.env.PIEGEN_RECEIPT_FILE);
	await link('Mandates');
	await page.getByRole('heading', { name: 'Sandbox preview test' }).waitFor();
	await page.getByText(/above ₹500\.01/).waitFor();
	await capture('Mandate-created');
	await button('Sign out').click();
	await see('Hidden request');
	assert.deepEqual(errors, []);
	console.log('Passed local preview, delayed save, ledger, receipt download, signed terms and sign-out');
}

async function main() {
	const browser = await chromium.launch(process.env.PIEGEN_CHROME
		? { executablePath: process.env.PIEGEN_CHROME } : { channel: 'chrome' });
	try {
		await check(browser);
	} finally {
		await browser.close();
	}
}

main().catch(error => {
	console.error(error);
	process.exitCode = 1;
});
