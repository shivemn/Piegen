package checkout

// stepJS runs in every page and frame, each round. It looks at its own
// document, takes the next step it can see, and returns what it did. It
// keeps its memory in window.__piegen, so a step isn't repeated too soon
// (pressing Netbanking twice would close it again).
//
// It matches what a person reads, not Razorpay's markup: "Mobile number",
// "Netbanking", the bank's name, "Continue", and the demo bank page's
// Success and Failure buttons.
const stepJS = `(() => {
  const a = __ARGS__;
  const st = window.__piegen || (window.__piegen = {});
  const now = Date.now();
  const since = k => now - (st[k] || 0);
  const vis = el => {
    if (!el) return false;
    const r = el.getBoundingClientRect(), s = getComputedStyle(el);
    return r.width > 0 && r.height > 0 && s.visibility !== 'hidden' && s.display !== 'none';
  };
  // The innermost visible element whose own text is exactly t.
  const byText = t => {
    let best = null;
    for (const el of document.querySelectorAll('button,[role=button],a,label,li,div,span,p')) {
      if (!vis(el) || (el.innerText || '').trim() !== t) continue;
      if (!best || best.contains(el)) best = el;
    }
    return best;
  };
  // press asks for a real click in the middle of el: the caller sends the
  // mouse events, so pages that only trust real clicks (popups) work.
  const press = (el, step) => {
    const target = el.closest('button,[role=button],a,label,li,[tabindex]') || el;
    target.scrollIntoView({block: 'center'});
    const r = target.getBoundingClientRect();
    return step + '|' + Math.round(r.left + r.width / 2) + '|' + Math.round(r.top + r.height / 2);
  };
  const text = (document.body && document.body.innerText) || '';

  // Razorpay's demo bank page.
  const ok = document.querySelector('button.success'), no = document.querySelector('button.danger');
  if (ok && no) {
    if (!st.bank) { st.bank = now; return press(a.fail ? no : ok, 'bank:answered'); }
    return 'bank:answered';
  }
  if (/payment successful/i.test(text)) return 'done:success';
  if (/payment failed/i.test(text) && st.bankSeen) return 'done:failure';
  if (!/\/checkout\//.test(location.pathname)) return 'idle';

  // Checkout. Contact details first.
  const tel = [...document.querySelectorAll('input')].find(i => vis(i) &&
    (i.type === 'tel' || /mobile|phone|contact/i.test([i.placeholder, i.name, i.id, i.getAttribute('aria-label')].join(' '))));
  const cont = byText('Continue') || byText('Proceed') || byText('Pay Now');
  if (tel && !byText('Netbanking')) {
    if (!tel.value) {
      if (since('typed') < 3000) return 'contact:waiting';
      st.typed = now;
      tel.focus();
      return 'type:contact'; // the caller types a.contact into the focused field
    }
    if (cont && since('contact') > 3000) { st.contact = now; return press(cont, 'contact:continue'); }
    return 'contact:waiting';
  }

  // Payment options: open Netbanking, pick the bank, continue.
  const bank = byText(a.bank);
  if (bank) {
    if (since('picked') > 3000 && !st.pickedOnce) { st.picked = now; st.pickedOnce = true; return press(bank, 'bank:picked'); }
    // A slow bank popup is not permission to submit again.
    if (cont && since('picked') > 500 && !st.pay) { st.pay = now; st.bankSeen = true; return press(cont, 'pay:continue'); }
    return 'pay:waiting';
  }
  const nb = byText('Netbanking');
  if (nb && since('nb') > 3000) { st.nb = now; return press(nb, 'netbanking:opened'); }
  return 'idle';
})()`
