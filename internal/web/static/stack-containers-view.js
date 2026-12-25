// The Overview's rows: which groups are open, each service's CPU and memory, and the head, the container news and the
// Logs picker kept in step with the latest read. The rows are swapped by HTMX (live-updates.js), so what the reader
// opened lives here and is put back after every swap. Nothing here changes server state.
(() => {
  const inventory = document.getElementById('stack-containers');
  if (!inventory) return;
  const usage = document.getElementById('stack-usage');
  const chosen = new Map(); // group name to whether the reader has it open

  function applyGroups() {
    for (const header of inventory.querySelectorAll('tr[data-group]')) {
      const name = header.dataset.group;
      const open = chosen.get(name) ?? header.dataset.openDefault === 'true';
      header.setAttribute('aria-expanded', String(open));
      header.querySelector('[data-svc-toggle]').setAttribute('aria-expanded', String(open));
      for (const row of header.parentElement.querySelectorAll('tr[data-member-of]')) {
        if (row.dataset.memberOf === name) row.hidden = !open;
      }
    }
  }
  function toggle(header, open) {
    chosen.set(header.dataset.group, open ?? header.getAttribute('aria-expanded') !== 'true');
    applyGroups();
  }
  inventory.addEventListener('click', event => {
    const header = event.target.closest('tr[data-group]');
    if (header && !event.target.closest('a')) toggle(header);
  });
  // Space and the arrow keys expand a selected group row through app.js.
  inventory.addEventListener('brine:row-toggle', event => {
    const header = event.target.closest('tr[data-group]');
    if (header) toggle(header, event.detail.expanded);
  });

  // The last reading is put into the rows, also into rows that have just been swapped in.
  function applyUsage(stale) {
    for (const source of usage.querySelectorAll('[data-usage-for]')) {
      const row = [...inventory.querySelectorAll('tr[data-usage-service]')].find(item => item.dataset.usageService === source.dataset.usageFor);
      if (!row) continue;
      for (const figure of ['cpu', 'memory']) {
        const from = source.querySelector(`[data-figure="${figure}"]`);
        const cell = row.querySelector(`[data-usage="${figure}"]`);
        cell.replaceChildren(...(from ? [...from.cloneNode(true).childNodes] : []));
      }
    }
    if (stale) inventory.querySelectorAll('.ui-meter-fig').forEach(meter => meter.classList.add('ui-meter-stale'));
  }
  let failed = false;
  usage.addEventListener('htmx:afterSwap', () => { failed = false; applyUsage(false); });
  // A read that fails leaves the last figures, shown as old.
  for (const type of ['htmx:responseError', 'htmx:sendError', 'htmx:timeout']) {
    usage.addEventListener(type, () => {
      failed = true;
      const { box, text } = BrineUI.alert(document, 'unknown', 'status');
      box.dataset.usageNote = '';
      text.textContent = usage.querySelector('[data-usage-for]') ? 'CPU and memory could not be read now. The figures shown are old.' : 'CPU and memory are not available.';
      usage.querySelectorAll('[data-usage-note]').forEach(note => note.remove());
      usage.prepend(box);
      applyUsage(true);
    });
  }

  function syncPage() {
    const template = inventory.querySelector('template[data-inventory-head]');
    if (!template) return;
    const part = name => template.content.querySelector(`[data-head-${name}]`);
    // Only what changed is replaced, so that focus stays and nothing is announced twice.
    const put = (target, from) => {
      if (!target || target.innerHTML.trim() === from.innerHTML.trim()) return;
      const focused = target.contains(document.activeElement);
      target.replaceChildren(...from.cloneNode(true).childNodes);
      window.htmx?.process(target);
      window.brineFormatTimes?.(target);
      if (focused) target.querySelector('a, button')?.focus({ preventScroll: true });
    };
    put(document.getElementById('stack-state'), part('mark'));
    put(document.getElementById('stack-pips'), part('pips'));
    put(document.getElementById('stack-service-news'), part('news'));
    const picker = document.getElementById('stack-logs-container');
    if (picker) {
      const selected = picker.value;
      put(picker, part('logs'));
      if ([...picker.options].some(option => option.value === selected)) picker.value = selected;
      picker.dispatchEvent(new CustomEvent('brine:log-options'));
    }
    const quiet = document.getElementById('stack-head-name');
    quiet?.classList.toggle('stack-head-quiet', Boolean(document.querySelector('.stack-news .ui-alert')));
  }

  // A failed read must not leave the last state presented as current.
  function markUnknown() {
    const mark = document.querySelector('#stack-state');
    if (mark) mark.innerHTML = '<span class="ui-mark ui-mark-unknown" role="img" aria-label="Container inventory unavailable; the last state is unknown." data-tip="Container inventory unavailable; the last state is unknown."></span><span data-observed hidden></span>';
    document.getElementById('stack-pips')?.replaceChildren();
    document.getElementById('stack-service-news')?.replaceChildren();
  }
  new MutationObserver(() => {
    if (inventory.querySelector('[role="alert"]') && !inventory.querySelector('[data-inventory]')) markUnknown();
  }).observe(inventory, { childList: true });

  // An action draws its row again with other buttons, so the keyboard would be at the top of the page. It goes back to
  // the row. After a click nothing does: a list that holds the focus is not read again.
  const acts = '[data-stack-container-action]';
  let acted = null;
  inventory.addEventListener('htmx:beforeRequest', event => {
    const button = event.detail.elt;
    if (button.matches(acts)) acted = button.matches(':focus-visible') ? { row: button.getAttribute('aria-describedby'), name: button.textContent } : null;
  });
  inventory.addEventListener('htmx:afterRequest', event => { if (acted && event.detail.elt.matches(acts)) acted.done = true; });
  function refocus() {
    if (!acted?.done) return;
    const { row, name } = acted;
    acted = null;
    if (document.activeElement !== document.body) return;
    const buttons = [...document.getElementById(row)?.closest('tr').querySelectorAll(acts) || []];
    (buttons.find(button => button.textContent === name) || buttons[0])?.focus({ preventScroll: true });
  }

  inventory.addEventListener('htmx:afterSwap', () => { syncPage(); applyGroups(); applyUsage(failed); refocus(); });
})();

// The Logs tab streams the stack's containers together, or one of them, and only while it is on screen.
(() => {
  const picker = document.getElementById('stack-logs-container');
  const panel = document.getElementById('panel-Logs');
  if (!picker || !panel) return;
  const follow = document.getElementById('follow-toggle');
  // Following is a kind of live update: it starts as the browser's preference says.
  if (!BrineUI.live.read().enabled) follow.checked = false;
  let paused = false;

  function show() {
    const none = !picker.options.length;
    document.getElementById('stack-logs').hidden = none;
    document.getElementById('stack-logs-none').hidden = !none;
    document.getElementById('container-logs').hidden = none;
    if (panel.hidden || document.hidden) {
      if (!paused) { window.brineLogs?.stop(); paused = true; }
      return;
    }
    const url = picker.selectedOptions[0]?.dataset.url || '';
    if (paused) window.brineLogs?.show('');
    paused = false;
    window.brineLogs?.show(url);
  }
  // A link to one container's logs wins; without one the preference decides what the tab opens with.
  let opened = false;
  function fromAddress() {
    const wanted = new URL(location.href).searchParams.get('service');
    let option = wanted && [...picker.options].find(item => item.value === wanted || item.dataset.service === wanted);
    if (!option && !opened && window.brineLogPrefs.read().view === 'single') option = picker.options[1];
    opened = picker.options.length > 0;
    if (option) picker.value = option.value;
  }
  picker.addEventListener('change', () => {
    const url = new URL(location.href);
    if (picker.value) url.searchParams.set('service', picker.value);
    else url.searchParams.delete('service');
    window.brineLogPrefs.write({ view: picker.value ? 'single' : 'all' });
    history.replaceState(history.state, '', url);
    show();
  });
  picker.addEventListener('brine:log-options', () => { if (!panel.hidden) show(); });
  document.addEventListener('brine:stack-tab-change', event => {
    if (event.detail.tab === 'Logs') fromAddress();
    queueMicrotask(show);
  });
  document.addEventListener('click', event => { if (event.target.closest('[data-open-logs]')) queueMicrotask(() => { fromAddress(); show(); }); });
  document.addEventListener('visibilitychange', show);
  // log-viewer.js is deferred after this script, and the tab may be open already.
  document.addEventListener('DOMContentLoaded', () => { fromAddress(); show(); }, { once: true });
})();
