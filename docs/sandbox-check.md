# Hosted sandbox acceptance check

Run this manually after Cloudflare Pages finishes deploying. It uses one fresh browser context and one disposable account on [the hosted sandbox](https://piegen.pages.dev/). It spends simulated rupees, approves and refunds a purchase, sets a random demo PIN and signs a mandate. Each run counts toward the public signup limit. Keep it out of frequent uptime probes.

With Node, npm and desktop Chrome installed, run from the repository root in PowerShell.

```powershell
$check = Join-Path $env:TEMP 'piegen-browser-check'
npm install --prefix $check --ignore-scripts playwright-core@1.66.1
$env:NODE_PATH = Join-Path $check 'node_modules'
$env:PIEGEN_REVIEW_DIR = $check
$env:PIEGEN_RECEIPT_FILE = Join-Path $check 'receipt.json'
node scripts/check_sandbox.cjs
```

Screenshots and receipt export are optional. Omit those two environment variables to avoid saving them. If Chrome is in a nonstandard location, set `PIEGEN_CHROME` to its executable. Use a Python environment with `cryptography` installed to verify the exported receipt separately.

```powershell
$key = (Invoke-RestMethod 'https://piegen-gateway.onrender.com/v1/receipts/key').public_key
python scripts/verify_receipt.py $env:PIEGEN_RECEIPT_FILE $key
```

The test holds the signed save response in the browser until Ledger opens. This checks that the late response cannot redirect the user. It also confirms that testing an example sends no mandate creation request. It does not check the deployed backend revision, database recovery or a real payment provider. Check the Render deployments, gateway `/readyz` and simulator `/healthz` separately.
