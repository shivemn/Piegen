// The pairing page: /push/pair#code=<one-time code>. Subscribes this
// browser for the user who made the link.
const $ = (id) => document.getElementById(id);
const code = new URLSearchParams(location.hash.slice(1)).get("code") || "";
history.replaceState(null, "", location.pathname);

function show(text) {
  $("result").textContent = text;
  $("result").hidden = false;
}

const b64 = (s) => Uint8Array.from(atob(s.replaceAll("-", "+").replaceAll("_", "/")), (c) => c.charCodeAt(0));

async function enable() {
  $("enable").disabled = true;
  try {
    if (!("serviceWorker" in navigator) || !("PushManager" in window)) {
      $("ios").hidden = !/iPhone|iPad/.test(navigator.userAgent);
      throw new Error("This browser cannot receive web push here.");
    }
    if (!code) throw new Error("This link is missing its code. Ask for a new one.");
    if ((await Notification.requestPermission()) !== "granted") throw new Error("Notifications were not allowed.");
    const reg = await navigator.serviceWorker.register("/sw.js", { scope: "/" });
    await navigator.serviceWorker.ready;
    const { public_key } = await (await fetch("/v1/push/key")).json();
    const sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: b64(public_key) });
    const r = await fetch("/v1/push/subscriptions", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ code, subscription: sub.toJSON() }),
    });
    const body = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(body.message || body.error || `HTTP ${r.status}`);
    show("Done. Approval requests will appear on this device.");
  } catch (err) {
    show(err.message);
    $("enable").disabled = false;
  }
}

$("enable").addEventListener("click", enable);
