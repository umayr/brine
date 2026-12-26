// The stack page's drift line checks again under the Live Updates preference:
// only while it is on, the page is visible and no dialog is open, and no more
// often than every 30 seconds, since each check is a plan on the stack's host.
// Refresh always checks, anew.
(function () {
  const floor = 30;
  let timer = 0;

  const line = () => document.getElementById('stack-drift');
  function eligible() {
    const el = line();
    return el && el.dataset.drift !== 'pending' && BrineUI.live.read().enabled &&
      document.visibilityState === 'visible' && !document.querySelector('dialog[open]');
  }
  function schedule() {
    clearTimeout(timer);
    timer = 0;
    if (!eligible()) return;
    timer = setTimeout(() => {
      timer = 0;
      if (eligible()) window.htmx?.trigger(line(), 'stack-drift');
    }, Math.max(BrineUI.live.read().interval, floor) * 1000);
  }
  // Each answer replaces the line; other parts of the page refresh on their own
  // and do not restart this timer.
  let current = null, blocked = false;
  document.addEventListener('htmx:afterSettle', () => {
    const el = line();
    if (el && el !== current) { current = el; schedule(); }
  });
  // A failed check leaves the last answer and tries again later.
  document.addEventListener('htmx:afterRequest', event => {
    if (!event.detail.successful && event.detail.elt === line()) schedule();
  });
  document.getElementById('stack-containers-refresh').addEventListener('click', () => {
    const el = line();
    window.htmx?.ajax('GET', el.getAttribute('hx-get') + '?fresh=1', { source: el, target: el, swap: 'outerHTML' });
  });
  document.addEventListener('visibilitychange', schedule);
  window.addEventListener('storage', event => { if (event.key === BrineUI.live.key || event.key === null) schedule(); });
  new MutationObserver(() => {
    const open = Boolean(document.querySelector('dialog[open]'));
    if (open !== blocked) { blocked = open; schedule(); }
  }).observe(document.body, { subtree: true, attributes: true, attributeFilter: ['open'] });
})();
