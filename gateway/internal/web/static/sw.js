// Piegen service worker: shows approval requests sent by web push and
// answers them from the notification's buttons.
self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", (e) => e.waitUntil(self.clients.claim()));

self.addEventListener("push", (e) => {
  let m;
  try {
    m = e.data.json();
  } catch {
    return;
  }
  if (m.kind === "alert") {
    e.waitUntil(self.registration.showNotification(m.title, { body: m.body, tag: `alert-${m.title}`, data: m }));
    return;
  }
  const reasons = (m.reasons || []).map((r) => r.replaceAll("_", " ")).join(", ");
  e.waitUntil(
    self.registration.showNotification(m.title, {
      body: reasons ? `${m.body}\n${reasons}` : m.body,
      tag: `approval-${m.intent_id}`,
      requireInteraction: true,
      data: m,
      // A step-up payment needs the PIN, which only the page can ask for.
      actions: m.step_up
        ? [{ action: "deny", title: "Deny" }]
        : [
            { action: "approve", title: "Approve" },
            { action: "deny", title: "Deny" },
          ],
    }),
  );
});

self.addEventListener("notificationclick", (e) => {
  const m = e.notification.data;
  e.notification.close();
  if (!m || m.kind === "alert") return;
  if ((e.action !== "approve" && e.action !== "deny") || (e.action === "approve" && m.step_up)) {
    e.waitUntil(self.clients.openWindow(m.url)); // tapped the notification itself, or needs the PIN
    return;
  }
  e.waitUntil(
    fetch(`/v1/approval-links/${encodeURIComponent(m.intent_id)}/${e.action}`, {
      method: "POST",
      headers: { "Piegen-Approval-Token": m.token },
    })
      .then(async (r) => {
        const body = await r.json().catch(() => ({}));
        const done = e.action === "approve" ? "Approved" : "Denied";
        return self.registration.showNotification(r.ok ? done : "Not done", {
          body: r.ok ? m.title.replace(/\?$/, "") : body.message || body.error || `HTTP ${r.status}`,
          tag: `approval-${m.intent_id}`,
        });
      })
      .catch(() => self.clients.openWindow(m.url)),
  );
});
