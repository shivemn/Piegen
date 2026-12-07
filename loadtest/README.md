# Load test

500 signed payment requests a second from 100 agents, then a burst of 20 payments at once from each of 100 more. Then a check that no mandate was overspent. The latest results are in [results.md](results.md) and the [README](../README.md#under-load).

## How it works

1. **`piegen-load prep`** registers a load-test user and 200 agents straight in Postgres, then signs a mandate for each through the gateway's API, as a user would. Then it writes every payment request k6 will send, already signed: `run/plan.json`, `run/steady.json` and `run/burst.json`. k6 has no Ed25519, so it can't sign requests itself. A signature is good for five minutes either side of its timestamp. Prep signs two minutes ahead, so the requests work from three minutes before prep until seven after.
2. **`k6 run loadtest/pay.js`** runs two scenarios, one after the other:
   - **steady**: a constant 500 requests a second for 60 seconds, spread over 100 agents. Each agent's mandate has room to spare, its amounts never repeat, and ten minutes of them stay under its approval threshold. So the policy's split-payment and repeat rules don't turn the run into a queue of approvals.
   - **burst**: each of 100 agents sends its 20 payments in one batch. Together they ask for ₹218 against a ₹100 cap. This is where an overspend would show.
3. **`piegen-load report`** waits for the rail to settle every payment. Then it checks each mandate: settled plus waiting never exceeds the cap, and the budget in Valkey matches Postgres to the paisa. It reads the gateway's own decision-time histogram from its metrics port, and writes `results.md`, `results.json` and the README table. It exits 1 if any mandate was overspent or disagrees, if more than 0.1% of requests failed, or if the gateway recorded a different number of payments than k6 got answers.

The gateway runs as deployed, with two exceptions. The per-agent rate limit (`PIEGEN_RATE_LIMIT`) is raised, since 5 payments a minute would refuse almost everything. The approval-fatigue limit (`PIEGEN_APPROVALS_PER_HOUR`) is also raised, so agents aren't suspended part way through. The risk model is the real one. It refuses most steady payments as `risk_high`, since one agent paying five times a second is not normal. The budget holds the money before the risk check and releases it after, so those requests still exercise the budget. The report times allowed payments separately, because they also wait for the rail.

## Run it

On GitHub: Actions → **load test** → Run workflow. It commits the results.

Locally, with the stack from `docker compose -f deploy/docker-compose.yml up -d`, and the gateway started with `PIEGEN_RATE_LIMIT=100000 PIEGEN_APPROVALS_PER_HOUR=100000 PIEGEN_METRICS_ADDR=:9464`:

```sh
go run ./gateway/cmd/piegen-load prep -db "$PIEGEN_DATABASE_URL"
k6 run loadtest/pay.js            # within a few minutes of prep, from the repository root
go run ./gateway/cmd/piegen-load report -db "$PIEGEN_DATABASE_URL" -redis "$PIEGEN_REDIS_URL" -readme README.md
```

`prep -rate`, `-duration`, `-agents`, `-burst-agents` and `-burst-size` change the shape. An agent can send at most 400 steady payments, since amounts mustn't repeat.
