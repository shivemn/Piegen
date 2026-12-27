# Hosted sandbox acceptance check

Run after Cloudflare Pages finishes deploying. The check uses a fresh browser and a disposable simulated session. It approves and refunds a purchase, sets a random demo PIN and signs a mandate. It checks same-origin requests and the format and signature of a downloaded browser receipt. For the local Pages runtime, set `$env:PIEGEN_LOCAL_PAGES='1'` before running the script. Omit it for the public site.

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
python scripts/verify_receipt.py $env:PIEGEN_RECEIPT_FILE --sandbox
```

The test delays one checkout response until the live feed opens and confirms that the app stays on that page. Only the three scripted checkouts should submit data. A simulated receipt verifies against its own embedded key. Check the separate Go stack with its own tests and trusted public key.
