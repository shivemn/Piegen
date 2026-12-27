# Piegen design decisions

This log records choices made during launch work. Each row includes the alternatives and the reason for the choice.

| Decision | Other options considered | Why |
| --- | --- | --- |
| Launch as a simulated UPI sandbox | Live settlement, hosted Razorpay test credentials | Visitors can learn the control flow without connecting an account. Keep provider testing separate. |
| Keep SvelteKit and the static build | Separate marketing site, server-rendered rewrite | One application can take a visitor from explanation to a signed session on the existing hosting setup. |
| Lead with a working payment preview | A video, a grid of feature cards, a login-only first screen | People can see a spending rule change an outcome before creating a sandbox. |
| Keep the key form visible for self-hosting, secondary on the hosted demo | Two equal calls to action, remove key login | A new visitor needs no credentials. Operators still need a direct path. |
| Use a cut pie mark, dark ink, warm paper and yellow | Existing navy split screen, banking blue, neon dark theme | The slice refers to delegated budgets. Yellow identifies actions without appropriating a verdict colour. |
| Retain local Anek Latin and tabular rupee figures | Remote fonts, a second display family | Local assets avoid another request destination and keep amounts aligned. |
| Use a receipt-shaped preview with three selectable checkouts | Static screenshot, auto-playing carousel, live checkout before consent | A visitor chooses the example and sees a plain-language reason. The preview is illustrative and never sends a request. |
| Open on the blocked request | Ordinary purchase, approval first | The hidden order explains why a gateway is useful. All three verdicts have text as well as colour. |
| Put the demo first on hosted builds and keep sign-in first elsewhere | One landing page with inactive demo buttons | Both versions expose only actions available in that environment. |
| Use a compact sidebar on desktop and wrapping navigation on phones | Hamburger menu, horizontal scroll | Approval counts and the other tools stay visible. |
| Keep the signed starter limits visible and link to current balances | Infer a balance from recent events, static spending chart | The event feed is bounded and may omit older spending or refunds. |
| Filter recent activity locally and leave complete history in Ledger | Server search, include every ledger event in the feed | The two views answer different questions. The result count only describes loaded decisions. |
| Put PIN setup in a disclosure inside Approvals | Separate settings page, prompt during checkout | Users can set a PIN before it is needed. The form flags that a bank PIN would be inappropriate. |
| Clear expired demo sessions and show a restart message | Silently create an account, keep reconnecting | A fresh mandate needs an intentional action. |
| Support HTTPS origins and loopback HTTP only | Arbitrary URLs, fixed hosted gateway | Self-hosting still works. Plain HTTP elsewhere and redirects are excluded. |
| Gate destructive resets with explicit operator configuration | Automatic resets on the demo flag alone, remove daily cleanup | Keep disposable sandboxes short-lived and require a deliberate storage choice. |
| Retain local Compose port numbers and bind them to loopback | Remove host ports, publish to all interfaces | Existing host tooling can reach the stack without exposing it on the LAN. |
| Distribute the starter terms across three steps and keep clock labels together | A dense first column, a separate tutorial | Phone and desktop checks showed an uneven footer and a time zone wrapping by itself. |
| Require an explicit provider test switch | Discover keys from a nearby environment file | Local integration runs should be reproducible and avoid creating test records in an external account. |
| Use the server-to-server test flow inside Compose | Embed a browser in the gateway image, require a desktop browser in the container | The shipped image is distroless. Browser checkout stays an optional host workflow. The container route requires provider enablement. |
| Preserve the stored ML data and check cross-platform log values within one adjacent float | Regenerate the dataset on Windows, use a tolerance across the entire table | Only two log columns differed. All labels, amounts, other features, configuration and stored data remain exact. |
| Select Go 1.27.5 in the workspace, modules, images and CI | Patch only the release image, keep the old local toolchain | Local checks found four standard library advisories. Selecting a patched compiler across build paths keeps development and release checks aligned. |
| Drive the response-delay test on a virtual clock and give the mock checkout browser a separate cold-start allowance | Increase all timeouts, skip browser tests | The first test now isolates a late response after delivery. The second still requires an actual callback. Runtime payment deadlines stay unchanged. |
| Put a local payment preview next to the mandate draft | Run a checkout, call the gateway on every edit, put the tool on its own page | Testing an idea must never sign a mandate or move money. The preview shows which draft limits apply and calls out live checks it cannot predict. |
| Allow paise in both draft and preview | Keep whole rupees, round fractions silently | Match the signed integer paise amounts and let people try a payment just above the approval threshold. |
| Expand a timeline on each feed item | A separate history page, a permanently expanded feed | Keep the feed scannable. Show the decision time and actual subsequent events in order, without filling missing times from the browser clock. |
| Keep the current sandbox gateway running until its storage scope is confirmed | Automatically authorize the reset during rollout | The existing reset can clear both stores. A website deployment alone cannot establish that every record is disposable. |
| Keep the chosen destination if a mandate finishes saving in the background | Disable navigation, always redirect to Mandates | A slow response should never take someone away from the page they just opened. The submitted terms stay fixed during signing. |
| Run the hosted browser check on demand with a fresh account | Reuse credentials, run a signup on every CI job | Preserve the public signup quota and isolate simulated payments. Save evidence only when requested. |
| Give search its own row on narrow screens | Keep every filter on one line, hide search behind an icon | The 375 px browser check showed only a sliver of the input. Showing the whole field keeps payee searches readable. |
| Deploy a stateless checkout Function on Cloudflare Pages | Paid Go containers, proxying the old host, a static-only walkthrough | Free-tier visitors get an actual edge response with no dependency on an external gateway. Keep the full Go stack available separately. |
| Store one disposable session in this browser | Shared account database, remote key storage, session in a query string | Refreshes retain holds and decisions. Sign-out clears local state. The demo makes no cross-device or independent enforcement claim. |
| Use distinct browser-signed simulation receipts | Claim a gateway signature, remove receipt downloads | Keep the verification exercise while making the source explicit and separating it from the Go receipt format. |
| Keep hosted scripted orders tied to the starter mandate | Let arbitrary mandates change the three scenarios | Predictable examples keep the landing page and checkout aligned. Explain this on the signing screen. |
