// The stack page's drift line checks again under the Live Updates preference:
// only while it is on, the page is visible and no dialog is open, and no more
// often than every 30 seconds, since each check is a plan on the stack's host.
// "Check again" is always there.
(function () {
  const key = 'brine-live-updates';
  const intervals = [5, 10, 30, 60];
  const floor = 30;
  let timer = 0;

  function prefs() {
    try {
      const value = JSON.parse(localStorage.getItem(key));
      return {
        enabled: typeof value?.enabled === 'boolean' ? value.enabled : true,
        interval: intervals.includes(value?.interval) ? value.interval : 5,
      };
    } catch (_) { return { enabled: true, interval: 5 }; }
  }
  const line = () => document.getElementById('stack-drift');
  function eligible() {
    const el = line();
    return el && el.dataset.drift !== 'pending' && prefs().enabled &&
      document.visibilityState === 'visible' && !document.querySelector('dialog[open]');
  }
  function schedule() {
    clearTimeout(timer);
    timer = 0;
    if (!eligible()) return;
    timer = setTimeout(() => {
      timer = 0;
      if (eligible()) window.htmx?.trigger(line(), 'stack-drift');
    }, Math.max(prefs().interval, floor) * 1000);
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
  document.addEventListener('visibilitychange', schedule);
  window.addEventListener('storage', event => { if (event.key === key || event.key === null) schedule(); });
  new MutationObserver(() => {
    const open = Boolean(document.querySelector('dialog[open]'));
    if (open !== blocked) { blocked = open; schedule(); }
  }).observe(document.body, { subtree: true, attributes: true, attributeFilter: ['open'] });
})();
