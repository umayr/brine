// Header attention pill and attention rows. The count is read lazily after load with an
// authenticated GET so no page render waits on it, then refreshed at the browser's
// live-update cadence. It pauses while the tab is hidden or a dialog is open. A failed
// read leaves the previous pill in place; it is never replaced by a zero.
(function () {
  const LIVE_KEY = 'brine-live-updates';
  const INTERVALS = [5, 10, 30, 60];
  const prefix = /^\(\d+\) /;
  let timer = 0;
  let loading = false;

  function prefs() {
    try {
      const v = JSON.parse(localStorage.getItem(LIVE_KEY));
      return { enabled: typeof v?.enabled === 'boolean' ? v.enabled : true, interval: INTERVALS.includes(v?.interval) ? v.interval : 5 };
    } catch (_) { return { enabled: true, interval: 5 }; }
  }

  function show(count) {
    document.title = (count > 0 ? `(${count}) ` : '') + document.title.replace(prefix, '');
  }

  async function load() {
    const pill = document.getElementById('attention-pill');
    if (!pill || loading) return;
    loading = true;
    try {
      const response = await fetch('/web/attention/count', { credentials: 'same-origin', cache: 'no-store', headers: { Accept: 'text/html' } });
      if (!response.ok || new URL(response.url).pathname !== '/web/attention/count') return;
      const next = new DOMParser().parseFromString(await response.text(), 'text/html').getElementById('attention-pill');
      if (!next) return;
      pill.replaceWith(next);
      show(Number(next.dataset.count) || 0);
    } catch (_) { /* keep what is shown */ } finally { loading = false; }
  }

  function schedule() {
    clearTimeout(timer);
    timer = 0;
    const p = prefs();
    if (!p.enabled) return;
    timer = setTimeout(() => {
      if (document.visibilityState === 'visible' && !document.querySelector('dialog[open]')) load();
      schedule();
    }, p.interval * 1000);
  }

  function start() {
    if (!document.getElementById('attention-pill')) return;
    load();
    schedule();
    document.addEventListener('visibilitychange', () => { if (document.visibilityState === 'visible') load(); });
    window.addEventListener('storage', event => { if (event.key === LIVE_KEY || event.key === null) schedule(); });
  }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', start, { once: true });
  else start();

  // Attention rows open their target when clicked anywhere but on a control.
  document.addEventListener('click', event => {
    const row = event.target.closest?.('.ui-attention-item[data-href]');
    if (!row || event.target.closest('a, button, input, label, summary, time')) return;
    location.assign(row.dataset.href);
  });
})();
