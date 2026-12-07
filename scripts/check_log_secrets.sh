#!/usr/bin/env bash
# Runs the gateway and the UPI simulator with fresh canary secrets, sends them
# payments and some bad requests, and fails if any secret shows up in their
# logs. Then it plants a secret in a copy of the log and fails if the scan
# doesn't notice, so a broken scanner can't pass quietly.
#
#   scripts/check_log_secrets.sh [bin dir]
#
# Needs PIEGEN_DATABASE_URL and PIEGEN_REDIS_URL, and bin/ holding gateway,
# railsim, piegen-load, piegen-logscan and piegen-keygen. Python 3 sends the
# requests.
set -euo pipefail
BIN=${1:-bin}
LOGS=$(mktemp -d)
trap 'kill $(jobs -p) 2>/dev/null || true' EXIT

export PIEGEN_WEBHOOK_SECRET="canary-webhook-$(head -c 12 /dev/urandom | od -An -tx1 | tr -d ' \n')"
export PIEGEN_RAILSIM_ADMIN_TOKEN="canary-admin-$(head -c 12 /dev/urandom | od -An -tx1 | tr -d ' \n')"
export PIEGEN_RECEIPT_KEY=$("$BIN/piegen-keygen" | sed -n 's/^private_seed=\([^ ]*\).*/\1/p')
export PIEGEN_VAPID_PRIVATE_KEY=$("$BIN/piegen-keygen" -vapid | sed -n 's/^PIEGEN_VAPID_PRIVATE_KEY=\([^ ]*\).*/\1/p')
SECRETS=PIEGEN_WEBHOOK_SECRET,PIEGEN_RAILSIM_ADMIN_TOKEN,PIEGEN_RECEIPT_KEY,PIEGEN_VAPID_PRIVATE_KEY

PIEGEN_RAILSIM_ADDR=127.0.0.1:8090 PIEGEN_RAILSIM_SETTLE_DELAY=50ms \
  PIEGEN_WEBHOOK_URL=http://127.0.0.1:8080/v1/rail/webhooks \
  "$BIN/railsim" > "$LOGS/railsim.log" 2>&1 &
PIEGEN_GATEWAY_ADDR=127.0.0.1:8080 PIEGEN_RAIL_URL=http://127.0.0.1:8090 PIEGEN_DRILL_EVERY=1m \
  PIEGEN_RECONCILE_EVERY=1m PIEGEN_RATE_LIMIT=1000 \
  "$BIN/gateway" > "$LOGS/gateway.log" 2>&1 &
up=0
for i in $(seq 1 60); do
  if curl -sf http://127.0.0.1:8080/healthz >/dev/null && curl -sf http://127.0.0.1:8090/healthz >/dev/null; then up=1; break; fi
  sleep 0.5
done
if [ $up = 0 ]; then echo "the stack did not come up"; tail -20 "$LOGS/gateway.log" "$LOGS/railsim.log"; exit 1; fi

# Payments, some of them failing at the bank.
"$BIN/piegen-load" prep -out "$LOGS/run" -agents 4 -rate 20 -duration 2 -burst-agents 2 -burst-size 10 >/dev/null
curl -sf -X PUT -H "Authorization: Bearer $PIEGEN_RAILSIM_ADMIN_TOKEN" -H 'Content-Type: application/json' \
  -d '{"fail_with":"BANK_DECLINED"}' http://127.0.0.1:8090/admin/faults/dairy@ybl >/dev/null || true
python3 - "$LOGS/run" <<'PY'
import json, sys, urllib.request
run = sys.argv[1]
reqs = json.load(open(f"{run}/steady.json")) + [q for b in json.load(open(f"{run}/burst.json")) for q in b]
for q in reqs:
    r = urllib.request.Request("http://127.0.0.1:8080" + q["path"], data=q["body"].encode(), headers=q["headers"], method="POST")
    try:
        urllib.request.urlopen(r).read()
    except urllib.error.HTTPError as e:
        e.read()
# A replayed request, a forged signature, a forged webhook, a wrong admin token.
q = reqs[0]
bad = [("POST", "/v1/intents", q["headers"], q["body"]),
       ("POST", "/v1/intents", {**q["headers"], "Piegen-Signature": "AAAA" + q["headers"]["Piegen-Signature"][4:]}, q["body"]),
       ("POST", "/v1/rail/webhooks", {"Content-Type": "application/json", "Railsim-Signature": "t=1,v1=00"}, '{"id":"evt_x"}')]
for m, p, h, b in bad:
    try:
        urllib.request.urlopen(urllib.request.Request("http://127.0.0.1:8080" + p, data=b.encode(), headers=h, method=m)).read()
    except urllib.error.HTTPError as e:
        e.read()
try:
    urllib.request.urlopen(urllib.request.Request("http://127.0.0.1:8090/admin/faults", headers={"Authorization": "Bearer wrong-token-0123456789"}))
except urllib.error.HTTPError as e:
    e.read()
PY
sleep 3 # settlements, webhooks and the refund drill, which runs at start
kill $(jobs -p) 2>/dev/null || true
wait 2>/dev/null || true

echo "gateway: $(wc -l < "$LOGS/gateway.log") lines, simulator: $(wc -l < "$LOGS/railsim.log") lines"
"$BIN/piegen-logscan" -env "$SECRETS" "$LOGS/gateway.log" "$LOGS/railsim.log"

# The scanner must catch a planted secret.
cp "$LOGS/gateway.log" "$LOGS/planted.log"
echo "{\"level\":\"WARN\",\"msg\":\"webhook refused\",\"err\":\"signed with $PIEGEN_WEBHOOK_SECRET\"}" >> "$LOGS/planted.log"
if "$BIN/piegen-logscan" -env "$SECRETS" "$LOGS/planted.log" > "$LOGS/planted.out"; then
  echo "piegen-logscan missed a secret planted in the log"; exit 1
fi
echo "a planted secret is caught: $(tail -1 "$LOGS/planted.out")"
