// Containers and Images lists: one filter box, state chips, a column menu, a Live
// indicator that follows the browser's live-update preference, and "Show N more"
// past 50 rows. Rows arrive as HTMX partials into the tbody; this script only
// filters, hides and counts them, never rewrites them.
(function () {
  const LIMIT = 50;
  const LIVE_KEY = 'brine-live-updates';
  const LIVE_INTERVALS = [5, 10, 30, 60];

  function livePrefs() {
    try {
      const v = JSON.parse(localStorage.getItem(LIVE_KEY));
      return {
        enabled: typeof v?.enabled === 'boolean' ? v.enabled : true,
        interval: LIVE_INTERVALS.includes(v?.interval) ? v.interval : 5,
      };
    } catch (_) { return { enabled: true, interval: 5 }; }
  }

  function init(view) {
    const controls = view.querySelector('[data-inventory-controls]');
    const body = document.getElementById(controls.dataset.inventoryControls);
    const footer = view.querySelector('[data-inventory-result]');
    const summary = footer.querySelector('[data-inventory-summary]');
    const more = footer.querySelector('[data-inventory-more]');
    const search = controls.querySelector('[data-inventory-search]');
    const chips = Array.from(controls.querySelectorAll('[data-chip]'));
    const count = view.querySelector('[data-inventory-count]');
    // The grouped list (paired hosts) keeps one table in each host's group.
    const grouped = body.hasAttribute('data-groups');
    const table = grouped ? body : body.closest('table');
    let chip = 'all';
    let expanded = false;

    function render() {
      const rows = Array.from(body.querySelectorAll('[data-inventory-row]'));
      if (!rows.length && !grouped) {
        const focus = document.activeElement;
        if (controls.contains(focus) || footer.contains(focus)) {
          (body.querySelector('button[hx-get]') || view.querySelector('h1')).focus();
        }
        controls.hidden = footer.hidden = true;
        summary.textContent = '';
        if (count) count.textContent = '';
        return;
      }
      controls.hidden = false;
      footer.hidden = !rows.length;
      if (count) count.textContent = String(rows.length);
      for (const button of chips) {
        const n = button.dataset.chip === 'all' ? rows.length : rows.filter(row => row.dataset.group === button.dataset.chip).length;
        const label = button.querySelector('[data-chip-count]');
        if (label.textContent !== String(n)) label.textContent = String(n);
      }
      const query = search.value.trim().toLowerCase();
      const matches = rows.filter(row => {
        if (chip !== 'all' && row.dataset.group !== chip) return false;
        if (!query) return true;
        const text = Array.from(row.cells).slice(0, -1).map(cell => cell.textContent).join(' ');
        return text.toLowerCase().includes(query);
      });
      const shown = new Set();
      if (grouped) {
        // Each group shows its own first rows. A group that has rows and no match
        // hides; one that is offline, loading or timed out stays, because nobody
        // knows whether it would match.
        const filtering = chip !== 'all' || query !== '';
        for (const group of body.querySelectorAll('[data-host-group]')) {
          const own = matches.filter(row => group.contains(row));
          (expanded ? own : own.slice(0, LIMIT)).forEach(row => shown.add(row));
          const holdsRows = group.dataset.hostState === 'rows' || group.dataset.hostState === 'stale';
          group.hidden = filtering && holdsRows && own.length === 0;
        }
      } else {
        (expanded ? matches : matches.slice(0, LIMIT)).forEach(row => shown.add(row));
      }
      rows.forEach(row => { row.hidden = !shown.has(row); });
      const text = matches.length
        ? `Showing ${shown.size} of ${matches.length}`
        : 'No matching results. Change the search or filter.';
      if (summary.textContent !== text) summary.textContent = text;
      const hiddenCount = matches.length - shown.size;
      more.hidden = hiddenCount <= 0;
      more.textContent = `Show ${hiddenCount} more`;
    }

    search.addEventListener('input', () => { expanded = false; render(); });
    for (const button of chips) {
      button.addEventListener('click', () => {
        chip = button.dataset.chip;
        expanded = false;
        chips.forEach(other => other.setAttribute('aria-pressed', String(other === button)));
        render();
      });
    }
    more.addEventListener('click', () => { expanded = true; render(); search.focus({ preventScroll: true }); });

    // Do not replace rows during background polling while someone is operating them
    // with the keyboard. Explicit retries and actions still run normally.
    body.addEventListener('htmx:beforeRequest', event => {
      const elt = event.detail.elt;
      if (grouped ? elt.matches('[data-host-group]') && elt.contains(document.activeElement)
        : elt === body && body.id === 'containers-body' && body.contains(document.activeElement)) event.preventDefault();
    });
    let actionFocus;
    body.addEventListener('htmx:beforeSwap', event => {
      const row = event.detail.target;
      if (grouped && row.matches('[data-host-group]') && event.detail.requestConfig?.elt === row && row.contains(document.activeElement)) {
        event.detail.shouldSwap = false;
      } else if (row === body && event.detail.requestConfig?.elt === body && body.contains(document.activeElement)) {
        event.detail.shouldSwap = false;
      } else if (row.matches('[data-inventory-row]') && row.contains(document.activeElement)) {
        actionFocus = row.id;
      }
    });
    document.body.addEventListener('htmx:afterSwap', event => {
      if (!actionFocus || event.detail.target?.id !== actionFocus) return;
      const row = document.getElementById(actionFocus);
      actionFocus = undefined;
      row?.cells[0]?.querySelector('a')?.focus({ preventScroll: true });
    });
    new MutationObserver(render).observe(body, { childList: true });
    body.addEventListener('htmx:afterSwap', event => { if (event.detail.target === body) render(); });

    // A row opens its detail page when clicked anywhere but on a control.
    body.addEventListener('click', event => {
      if (event.target.closest('a, button, input, label, summary, select')) return;
      const href = event.target.closest('[data-href]')?.dataset.href;
      if (href) location.assign(href);
    });

    initColumns(view, table);
    initLive(view, body);
    render();
  }

  function initColumns(view, table) {
    const menu = view.querySelector('[data-columns]');
    if (!menu) return;
    const key = `brine-columns-${menu.dataset.columns}`;
    const boxes = Array.from(menu.querySelectorAll('[data-col-toggle]'));
    let saved = {};
    try { saved = JSON.parse(localStorage.getItem(key)) || {}; } catch (_) { /* defaults */ }
    for (const box of boxes) if (typeof saved[box.dataset.colToggle] === 'boolean') box.checked = saved[box.dataset.colToggle];
    function apply() {
      table.dataset.hide = boxes.filter(box => !box.checked).map(box => box.dataset.colToggle).join(' ');
    }
    apply();
    for (const box of boxes) {
      box.addEventListener('change', () => {
        apply();
        try { localStorage.setItem(key, JSON.stringify(Object.fromEntries(boxes.map(b => [b.dataset.colToggle, b.checked])))); } catch (_) { /* this tab only */ }
      });
    }
    menu.addEventListener('keydown', event => {
      if (event.key === 'Escape' && menu.open) {
        event.stopPropagation();
        menu.open = false;
        menu.querySelector('summary').focus();
      }
    });
    document.addEventListener('click', event => { if (menu.open && !menu.contains(event.target)) menu.open = false; });
  }

  // The Live button shows the browser's preference and refreshes on request. Polling
  // follows that preference and pauses while the tab is hidden, a dialog is open, or
  // focus is inside the rows.
  function initLive(view, body) {
    const button = view.querySelector('[data-live]');
    if (!button) return;
    const label = button.querySelector('[data-live-label]');
    const grouped = body.hasAttribute('data-groups');
    let timer = 0;
    // Grouped: only the groups on screen are read by the timer, each one at a time.
    // A manual refresh asks every group.
    const visible = new Set();
    const watcher = grouped && 'IntersectionObserver' in window ? new IntersectionObserver(entries => {
      for (const entry of entries) { if (entry.isIntersecting) visible.add(entry.target); else visible.delete(entry.target); }
    }) : null;
    function watch() {
      if (!watcher) return;
      body.querySelectorAll('[data-host-group]').forEach(group => watcher.observe(group));
      for (const group of visible) if (!group.isConnected) visible.delete(group);
    }
    if (grouped) { watch(); new MutationObserver(watch).observe(body, { childList: true }); }
    function refresh(manual = true) {
      if (!grouped) { window.htmx?.trigger(body, 'inventory-refresh'); return; }
      for (const group of body.querySelectorAll('[data-host-group]')) {
        if (manual || !watcher || visible.has(group)) window.htmx?.trigger(group, 'inventory-refresh');
      }
    }
    function schedule() {
      clearTimeout(timer);
      timer = 0;
      const prefs = livePrefs();
      const text = prefs.enabled ? `Live · ${prefs.interval}s` : 'Refresh';
      if (label.textContent !== text) label.textContent = text;
      button.toggleAttribute('data-off', !prefs.enabled);
      button.title = prefs.enabled ? `Refreshes every ${prefs.interval}s while visible. Refresh now` : 'Live updates are off (Settings). Refresh now';
      if (!prefs.enabled) return;
      timer = setTimeout(() => {
        if (document.visibilityState === 'visible' && !document.querySelector('dialog[open]')) refresh(false);
        schedule();
      }, prefs.interval * 1000);
    }
    button.addEventListener('click', () => refresh(true));
    window.addEventListener('storage', event => { if (event.key === LIVE_KEY || event.key === null) schedule(); });
    schedule();
  }

  function start() { document.querySelectorAll('[data-inventory-view]').forEach(init); }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', start, { once: true });
  else start();
})();
