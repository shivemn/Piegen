// The approval page: /approve/<intent id>#t=<one-time token>.
// The token sits in the URL fragment, which browsers never send to servers.
const REASONS = {
  over_approval_threshold: "Above the amount you approve by hand",
  risk_elevated: "Unusual for this agent",
  risk_high: "Very unusual for this agent",
  risk_unavailable: "The risk check could not run",
};
const $ = (id) => document.getElementById(id);
const intentID = decodeURIComponent(location.pathname.split("/").pop());
const token = new URLSearchParams(location.hash.slice(1)).get("t") || "";
history.replaceState(null, "", location.pathname); // keep the token out of history and screenshots

function show(text) {
  $("result").textContent = text;
  $("result").hidden = false;
}

async function call(method, suffix = "", body) {
  const r = await fetch(`/v1/approval-links/${encodeURIComponent(intentID)}${suffix}`, {
    method,
    headers: { "Piegen-Approval-Token": token, ...(body ? { "Content-Type": "application/json" } : {}) },
    body: body ? JSON.stringify(body) : undefined,
  });
  return { ok: r.ok, status: r.status, body: await r.json().catch(() => ({})) };
}

function explain(res) {
  const why = {
    link_used: "This link was already used. Each notification works once.",
    link_expired: "This request expired, so the payment did not go ahead.",
    link_unknown: "This link is not valid.",
    approval_expired: "This request expired, so the payment did not go ahead.",
    already_decided: "This payment was already decided.",
    step_up_required: "Enter your PIN to approve a payment this large.",
    pin_not_set: "Set a PIN first: payments this large need one.",
    pin_wrong: `Wrong PIN. ${res.body.tries_left} ${res.body.tries_left === 1 ? "try" : "tries"} left before it locks.`,
    pin_locked: `Too many wrong PINs. Try again after ${new Date(res.body.locked_until).toLocaleTimeString()}.`,
  };
  return why[res.body.error] || res.body.message || `Something went wrong (HTTP ${res.status}).`;
}

let stepUp = false;

async function decide(action) {
  const pin = $("pin").value;
  if (action === "approve" && stepUp && !/^[0-9]{4,8}$/.test(pin)) {
    return show("Enter your PIN (4 to 8 digits) to approve.");
  }
  $("approve").disabled = $("deny").disabled = true;
  const res = await call("POST", `/${action}`, action === "approve" && stepUp ? { pin } : undefined);
  if (!res.ok && ["pin_wrong", "step_up_required"].includes(res.body.error)) {
    $("pin").value = ""; // let them try again: a wrong PIN does not use up the link
    $("approve").disabled = $("deny").disabled = false;
    return show(explain(res));
  }
  $("buttons").hidden = $("pin-row").hidden = true;
  if (!res.ok) return show(explain(res));
  show(action === "approve" ? `Approved. The payment is ${res.body.state.replace("_", " ")}.` : "Denied. No money moved.");
}

async function load() {
  if (!token) {
    $("loading").hidden = true;
    return show("This link is missing its token. Open it from the notification.");
  }
  const res = await call("GET");
  $("loading").hidden = true;
  if (!res.ok) return show(explain(res));
  const a = res.body;
  $("amount").textContent = a.amount;
  $("payee").textContent = a.payee_vpa;
  $("who").textContent = `Agent ${a.agent_id}${a.purpose ? ` · ${a.purpose}` : ""} · risk score ${a.risk_score}`;
  for (const r of a.reasons.slice(0, 3)) {
    const li = document.createElement("li");
    li.textContent = REASONS[r] || r.replaceAll("_", " ");
    $("reasons").append(li);
  }
  const tick = () => {
    const left = Math.max(0, Math.round((new Date(a.expires_at) - Date.now()) / 1000));
    $("expiry").textContent = left ? `Expires in ${Math.floor(left / 60)}:${String(left % 60).padStart(2, "0")}` : "Expired";
    if (!left) $("approve").disabled = $("deny").disabled = true;
  };
  tick();
  setInterval(tick, 1000);
  stepUp = a.step_up;
  $("pin-row").hidden = !stepUp;
  $("details").hidden = false;
}

$("approve").addEventListener("click", () => decide("approve"));
$("deny").addEventListener("click", () => decide("deny"));
load();
