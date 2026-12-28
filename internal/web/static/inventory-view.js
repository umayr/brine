// Containers and Images lists: one filter box, state chips and a Live indicator
// that follows the browser's live-update preference. Rows arrive as HTMX partials;
// this script only filters, hides and counts them, never rewrites them.
// Images past 50 stay behind "Show more"; containers are in groups by stack,
// closed unless something is wrong.
(function () {
  const LIMIT = 50;

  // What each swap drew, so that the same answer again is left alone and nothing under the reader
  // moves. Rows whose elements or text have changed since are drawn again; a clock running is not a
  // change.
  const drawn = new WeakMap(); // element to the answer it shows
  const touched = records => records.some(record => !(record.target.nodeType === 1 ? record.target : record.target.parentElement)?.closest('time'));
  function keep(element, answer) {
    const shown = { answer, changed: false };
    shown.observer = new MutationObserver(records => { shown.changed ||= touched(records); });
    shown.observer.observe(element, { childList: true, characterData: true, subtree: true });
    drawn.set(element, shown);
  }
  function shows(element, answer) {
    const shown = drawn.get(element);
    return shown?.answer === answer && !shown.changed && !touched(shown.observer.takeRecords());
  }

  function init(view) {
    const controls = view.querySelector('[data-inventory-controls]');
    const body = document.getElementById(controls.dataset.inventoryControls);
    const footer = view.querySelector('[data-inventory-result]');
    const summary = view.querySelector('[data-inventory-summary]');
    const more = footer?.querySelector('[data-inventory-more]');
    const search = controls.querySelector('[data-inventory-search]');
    const chips = Array.from(controls.querySelectorAll('[data-chip]'));
    // What stands beside a chip while it is chosen. It names hosts, and leads to those
    // with something under that chip.
    const offer = controls.querySelector('[data-chip-action]');
    function offerFor(rows) {
      const links = offer.matches('a') ? [offer] : [...offer.querySelectorAll('a')];
      const there = links.map(link => {
        const host = link.dataset.chipHost;
        return rows.some(row => has(row, offer.dataset.chipAction) && (!host || row.closest('[data-host-group]')?.dataset.hostGroup === host));
      });
      links.forEach((link, i) => { if (link !== offer) link.hidden = !there[i]; });
      offer.hidden = chip !== offer.dataset.chipAction || !there.includes(true);
    }
    const tree = view.dataset.inventoryView === 'containers';
    // The grouped list (paired hosts) keeps one table or list in each host's group.
    const grouped = body.hasAttribute('data-groups');
    // A link can ask for one filter, such as ?show=nolimit.
    const asked = new URLSearchParams(location.search).get('show');
    let chip = chips.some(button => button.dataset.chip === asked) ? asked : 'all';
    chips.forEach(button => button.setAttribute('aria-pressed', String(button.dataset.chip === chip)));
    let expanded = false;

    const has = (row, name) => (row.dataset.tags || '').split(' ').includes(name);
    const textOf = row => row.dataset.search;

    function render() {
      const rows = Array.from(body.querySelectorAll('[data-inventory-row]'));
      const finds = [search.closest('.ui-filter'), chips[0]?.parentElement].filter(Boolean);
      if (offer) offerFor(rows);
      if (!rows.length && !grouped) {
        const loading = body.querySelector('.ui-lines-wait');
        const focus = document.activeElement;
        if (!loading && (finds.some(part => part.contains(focus)) || footer?.contains(focus))) {
          (body.querySelector('button[hx-get]') || view.querySelector('h1')).focus();
        }
        finds.forEach(part => { part.hidden = !loading; });
        if (footer) footer.hidden = true;
        summary.textContent = '';
        return;
      }
      finds.forEach(part => { part.hidden = false; });
      if (footer) footer.hidden = !rows.length;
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
      for (const button of body.querySelectorAll('[data-ctr-open]')) {
        const members = document.getElementById(button.getAttribute('aria-controls'));
        const any = Array.from(members.children).some(row => shown.has(row));
        button.closest('li').hidden = filtering && !any;
        const show = open => { button.setAttribute('aria-expanded', String(open)); members.hidden = !open; };
        if (filtering && any && !('was' in button.dataset)) {
          button.dataset.was = button.getAttribute('aria-expanded');
          show(true);
        } else if (!filtering && 'was' in button.dataset) {
          show(button.dataset.was === 'true');
          delete button.dataset.was;
        }
      }
      for (const list of body.querySelectorAll('[data-ctr-list]')) {
        const none = !Array.from(list.children).some(item => !item.hidden);
        list.hidden = none;
        if (list.previousElementSibling?.matches('.ctr-label')) list.previousElementSibling.hidden = none;
      }
      const text = !matches.length ? (rows.length ? 'No matches' : '')
        : shown.size < rows.length ? `Showing ${shown.size} of ${rows.length}` : '';
      if (summary.textContent !== text) summary.textContent = text;
      if (!more) return;
      const hiddenCount = matches.length - shown.size;
      more.hidden = hiddenCount <= 0;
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
    more?.addEventListener('click', () => { expanded = true; render(); search.focus({ preventScroll: true }); });

    // Do not replace rows during background polling while someone is operating them
    // with the keyboard. Explicit retries still run.
    body.addEventListener('htmx:beforeRequest', event => {
      const elt = event.detail.elt;
      if (grouped ? elt.matches('[data-host-group]') && elt.contains(document.activeElement)
        : elt === body && body.id === 'containers-body' && body.contains(document.activeElement)) event.preventDefault();
    });
    const answers = new WeakMap(); // request to the answer it is about to draw
    body.addEventListener('htmx:beforeSwap', event => {
      const { target, xhr, serverResponse } = event.detail;
      if (grouped && target.matches('[data-host-group]') && event.detail.requestConfig?.elt === target && target.contains(document.activeElement)) {
        event.detail.shouldSwap = false;
      } else if (target === body && event.detail.requestConfig?.elt === body && body.contains(document.activeElement)) {
        event.detail.shouldSwap = false;
      } else if (event.detail.shouldSwap && (grouped ? target.matches('[data-host-group]') : target === body)) {
        // A group that is still being read asks again because its new markup says to.
        if (!(grouped && /\bload\b/.test(target.getAttribute('hx-trigger'))) && shows(target, serverResponse)) {
          event.detail.shouldSwap = false;
          window.brineFormatTimes?.(target); // "Last seen" still moves
        } else answers.set(xhr, serverResponse);
      }
    });
    new MutationObserver(render).observe(body, { childList: true });
    body.addEventListener('htmx:afterSwap', event => {
      const { target, xhr } = event.detail;
      const element = target === body ? body : document.getElementById(target.id);
      if (element && answers.has(xhr)) { keep(element, answers.get(xhr)); answers.delete(xhr); }
      if (target === body) render();
    });

    initLive(view, body);
    render();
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
      const prefs = BrineUI.live.read();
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
    window.addEventListener('storage', event => { if (event.key === BrineUI.live.key || event.key === null) schedule(); });
    schedule();
  }

  function start() { document.querySelectorAll('[data-inventory-view]').forEach(init); }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', start, { once: true });
  else start();
})();
