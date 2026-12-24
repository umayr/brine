// Containers and Images lists: one filter box, state chips and a Live indicator
// that follows the browser's live-update preference. Rows arrive as HTMX partials;
// this script only filters, hides, opens and counts them, never rewrites them.
// Images past 50 stay behind "Show N more"; containers are in groups by stack,
// closed unless something is wrong.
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
    const summary = view.querySelector('[data-inventory-summary]');
    const more = footer?.querySelector('[data-inventory-more]');
    const search = controls.querySelector('[data-inventory-search]');
    const chips = Array.from(controls.querySelectorAll('[data-chip]'));
    const count = view.querySelector('[data-inventory-count]');
    const tree = view.dataset.inventoryView === 'containers';
    // The grouped list (paired hosts) keeps one table or list in each host's group.
    const grouped = body.hasAttribute('data-groups');
    // What the reader opened or closed, by group: a read does not undo it.
    const chosen = new Map();
    // The apps ticked to be brought in, by host: a read does not untick them.
    const ticked = new Map();
    let chip = 'all';
    let expanded = false;

    const has = (row, name) => (row.dataset.tags || '').split(' ').includes(name);
    const textOf = row => row.dataset.search
      ?? Array.from(row.cells).slice(0, -1).map(cell => cell.textContent).join(' ').toLowerCase();

    function render() {
      const rows = Array.from(body.querySelectorAll('[data-inventory-row]'));
      if (!rows.length && !grouped) {
        const focus = document.activeElement;
        if (controls.contains(focus) || footer?.contains(focus)) {
          (body.querySelector('button[hx-get]') || view.querySelector('h1')).focus();
        }
        controls.hidden = true;
        if (footer) footer.hidden = true;
        summary.textContent = '';
        if (count) count.textContent = '';
        return;
      }
      controls.hidden = false;
      if (footer) footer.hidden = !rows.length;
      if (count) count.textContent = String(rows.length);
      if (tree) search.placeholder = `Filter ${rows.length} ${rows.length === 1 ? 'container' : 'containers'}`;
      for (const button of chips) {
        const name = button.dataset.chip;
        const n = name === 'all' ? rows.length : rows.filter(row => has(row, name)).length;
        const label = button.querySelector('[data-chip-count]');
        if (label.textContent !== String(n)) label.textContent = String(n);
        // A chip that would show nothing is left out, unless it is the one in use.
        button.hidden = name !== 'all' && n === 0 && name !== chip;
      }
      const query = search.value.trim().toLowerCase();
      const filtering = chip !== 'all' || query !== '';
      const matches = rows.filter(row => (chip === 'all' || has(row, chip)) && (!query || textOf(row).includes(query)));
      const shown = new Set();
      if (tree) {
        matches.forEach(row => shown.add(row));
      } else if (grouped) {
        // Each group shows its own first rows.
        for (const group of body.querySelectorAll('[data-host-group]')) {
          const own = matches.filter(row => group.contains(row));
          (expanded ? own : own.slice(0, LIMIT)).forEach(row => shown.add(row));
        }
      } else {
        (expanded ? matches : matches.slice(0, LIMIT)).forEach(row => shown.add(row));
      }
      rows.forEach(row => { row.hidden = !shown.has(row); });
      // A group that has rows and no match hides; one that is offline, loading or
      // timed out stays, because nobody knows whether it would match.
      for (const group of body.querySelectorAll('[data-host-group]')) {
        const holdsRows = group.dataset.hostState === 'rows' || group.dataset.hostState === 'stale';
        group.hidden = filtering && holdsRows && !matches.some(row => group.contains(row));
      }
      // Stacks: a filter opens every group that has a match and hides the others.
      for (const button of body.querySelectorAll('[data-ctr-chev]')) {
        const members = document.getElementById(button.getAttribute('aria-controls'));
        const any = Array.from(members.children).some(row => shown.has(row));
        button.closest('li').hidden = filtering && !any;
        const open = filtering ? any : chosen.get(button.dataset.ctrKey) ?? button.getAttribute('data-default') === 'true';
        button.setAttribute('aria-expanded', String(open));
        members.hidden = !open;
      }
      for (const list of body.querySelectorAll('.ctr-list')) {
        const none = !Array.from(list.children).some(item => !item.hidden);
        list.hidden = none;
        if (list.previousElementSibling?.matches('.ctr-label')) list.previousElementSibling.hidden = none;
      }
      const text = !matches.length ? 'No matching results. Change the search or filter.'
        : tree && !filtering ? '' : `Showing ${shown.size} of ${matches.length}`;
      if (summary.textContent !== text) summary.textContent = text;
      if (!more) return;
      const hiddenCount = matches.length - shown.size;
      more.hidden = hiddenCount <= 0;
      more.textContent = `Show ${hiddenCount} more`;
    }

    // The server says which groups start open; keep that before the script changes it.
    function remember() {
      for (const button of body.querySelectorAll('[data-ctr-chev]:not([data-default])')) {
        button.dataset.default = button.getAttribute('aria-expanded');
      }
    }
    function open(button, next) {
      chosen.set(button.dataset.ctrKey, next);
      button.setAttribute('aria-expanded', String(next));
      document.getElementById(button.getAttribute('aria-controls')).hidden = !next;
    }
    function tick() {
      for (const form of body.querySelectorAll('[data-bring-several]')) {
        const host = form.elements.host.value;
        const boxes = Array.from(form.elements).filter(box => box.name === 'project');
        const on = ticked.get(host) ?? new Set();
        boxes.forEach(box => { box.checked = on.has(box.value); });
        const n = boxes.filter(box => box.checked).length;
        const button = form.querySelector('button');
        button.disabled = n === 0;
        button.textContent = n ? `Review ${n}` : 'Review';
      }
    }
    body.addEventListener('change', event => {
      const form = event.target.form;
      if (!form?.matches('[data-bring-several]')) return;
      const host = form.elements.host.value;
      const on = ticked.get(host) ?? new Set();
      if (event.target.checked) on.add(event.target.value); else on.delete(event.target.value);
      ticked.set(host, on);
      tick();
    });
    // The keyboard layer opens and closes a selected group itself.
    body.addEventListener('brine:row-toggle', event => {
      const button = event.target.querySelector('[data-ctr-chev]');
      if (button) chosen.set(button.dataset.ctrKey, event.detail.expanded);
    });

    search.addEventListener('input', () => { expanded = false; render(); });
    for (const button of chips) {
      button.addEventListener('click', () => {
        chip = button.dataset.chip;
        expanded = false;
        chips.forEach(other => other.setAttribute('aria-pressed', String(other === button)));
        render();
      });
    }
    more?.addEventListener('click', () => { expanded = true; render(); search.focus({ preventScroll: true }); });

    // Do not replace rows during background polling while someone is operating them
    // with the keyboard. Explicit retries still run.
    body.addEventListener('htmx:beforeRequest', event => {
      const elt = event.detail.elt;
      if (grouped ? elt.matches('[data-host-group]') && elt.contains(document.activeElement)
        : elt === body && body.id === 'containers-body' && body.contains(document.activeElement)) event.preventDefault();
    });
    body.addEventListener('htmx:beforeSwap', event => {
      const target = event.detail.target;
      if (grouped && target.matches('[data-host-group]') && event.detail.requestConfig?.elt === target && target.contains(document.activeElement)) {
        event.detail.shouldSwap = false;
      } else if (target === body && event.detail.requestConfig?.elt === body && body.contains(document.activeElement)) {
        event.detail.shouldSwap = false;
      }
    });
    const changed = () => { remember(); tick(); render(); };
    new MutationObserver(changed).observe(body, { childList: true });
    body.addEventListener('htmx:afterSwap', event => { if (event.detail.target === body) changed(); });

    // A row opens its detail page when clicked anywhere but on a control. A group
    // with no page of its own opens or closes.
    body.addEventListener('click', event => {
      const chevron = event.target.closest('[data-ctr-chev]');
      if (chevron) { open(chevron, chevron.getAttribute('aria-expanded') !== 'true'); return; }
      if (event.target.closest('a, button, input, label, summary, select, [data-tip]')) return;
      const row = event.target.closest('[data-row]');
      if (row?.dataset.href) location.assign(row.dataset.href);
      else {
        const own = row?.querySelector('[data-ctr-chev]');
        if (own) open(own, own.getAttribute('aria-expanded') !== 'true');
      }
    });

    initLive(view, body);
    changed();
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
