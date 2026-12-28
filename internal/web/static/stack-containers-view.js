// The Overview's rows: each service's CPU and memory, the last log lines of one that is wrong, and the head, the host's
// notice and the Logs picker kept in step with the latest read. The rows are swapped by HTMX (live-updates.js), so what
// was read lives here and is put back after every swap. Nothing here changes server state.
(() => {
  const inventory = document.getElementById('stack-containers');
  if (!inventory) return;
  const usage = document.getElementById('stack-usage');

  // The last reading is put into the rows, also into rows that have just been swapped in. A group shows the sum of its
  // service.
  let failed = false;
  function applyUsage() {
    for (const source of usage.querySelectorAll('[data-usage-for]')) {
      const row = [...inventory.querySelectorAll('li[data-usage-service]')].find(item => item.dataset.usageService === source.dataset.usageFor);
      for (const cell of row?.querySelectorAll(':scope > [data-usage]') || []) {
        const from = source.querySelector(`[data-figure="${cell.dataset.usage}"]`);
        cell.replaceChildren(...(from ? from.cloneNode(true).childNodes : []));
        cell.classList.toggle('stack-figure-stale', failed);
      }
    }
  }
  usage.addEventListener('htmx:afterSwap', () => { failed = false; applyUsage(); });
  // A read that fails leaves the last figures, shown as old.
  for (const type of ['htmx:responseError', 'htmx:sendError', 'htmx:timeout']) {
    usage.addEventListener(type, () => {
      failed = true;
      const { box, text } = BrineUI.alert(document, 'unknown', 'status');
      box.dataset.usageNote = '';
      text.textContent = usage.querySelector('[data-usage-for]') ? 'CPU and memory are old' : 'CPU and memory not readable';
      usage.querySelectorAll('[data-usage-note]').forEach(note => note.remove());
      usage.prepend(box);
      applyUsage();
    });
  }
  // They are read only while the Overview is on screen. With Live Updates off they are read once, and again on Refresh.
  let usageReadAt = 0;
  function usageDue() {
    if (document.hidden || document.querySelector('dialog[open]') || !document.getElementById('panel-Overview').checkVisibility()) return false;
    if (!usageReadAt) return true;
    const { enabled, interval } = BrineUI.live.read();
    return enabled && Date.now() - usageReadAt >= interval * 1000 - 500;
  }
  usage.addEventListener('htmx:beforeRequest', () => { usageReadAt = Date.now(); });
  document.getElementById('stack-containers-refresh').addEventListener('click', () => htmx.trigger(usage, 'usage-read'));
  setInterval(() => { if (usageDue()) htmx.trigger(usage, 'usage-read'); }, 1000);

  // The last log lines of a container are read when its row is opened, and only then: a swap that puts back an open row
  // reads nothing.
  const lines = new Map(); // address of the lines to what was read there
  const open = new Set();
  new MutationObserver(changes => {
    for (const { target } of changes) {
      const place = target.querySelector(':scope > [data-last-lines]');
      if (!place) continue;
      const { lastLines } = place.dataset;
      if (target.hidden) open.delete(lastLines);
      else if (!open.has(lastLines)) { open.add(lastLines); readLines(place); }
    }
  }).observe(inventory, { subtree: true, attributes: true, attributeFilter: ['hidden'] });
  async function readLines({ dataset: { lastLines } }) {
    let said = 'The log could not be read.';
    try {
      const res = await fetch(lastLines, { cache: 'no-store', signal: AbortSignal.timeout(15000) });
      const stream = res.ok && !res.redirected ? await res.text() : '';
      const read = [...stream.matchAll(/^data: (\{.*\})$/gm)].flatMap(([, data]) => JSON.parse(data).lines || []);
      // Only a stream that came to its end can say that there is nothing.
      if (read.length) said = read.map(([, , text]) => text).join('\n');
      else if (/^event: done$/m.test(stream)) said = 'It wrote nothing.';
    } catch { /* What was said above stands. */ }
    lines.set(lastLines, said);
    applyLines();
  }
  function applyLines() {
    for (const place of inventory.querySelectorAll('[data-last-lines]')) {
      const said = lines.get(place.dataset.lastLines);
      place.hidden = said === undefined;
      if (said !== undefined) place.textContent = said;
    }
  }

  // A row's newer version opens the row on its "Change version", which writes nothing until pressed.
  inventory.addEventListener('click', event => {
    const newer = event.target.closest('[data-newer]');
    if (!newer) return;
    const row = newer.closest('[data-row]');
    const opener = row.querySelector(':scope > .stack-row-name > .ui-opens-row');
    if (opener.getAttribute('aria-expanded') !== 'true') opener.click();
    row.querySelector(`:scope > .stack-row-more input[name=tag][value="${CSS.escape(newer.dataset.newer)}"] ~ button`)?.focus();
  });

  function syncPage() {
    const template = inventory.querySelector('template[data-inventory-head]');
    if (!template) return;
    // Only what changed is replaced, so that focus stays and nothing is announced twice.
    const put = (target, name) => {
      const from = template.content.querySelector(`[data-head-${name}]`);
      if (!target || target.innerHTML.trim() === from.innerHTML.trim()) return;
      const focused = target.contains(document.activeElement);
      target.replaceChildren(...from.cloneNode(true).childNodes);
      window.htmx?.process(target);
      window.brineFormatTimes?.(target);
      if (focused) target.querySelector('a, button')?.focus({ preventScroll: true });
    };
    put(document.getElementById('stack-state'), 'mark');
    put(document.getElementById('stack-host-news'), 'silent');
    const picker = document.getElementById('stack-logs-container');
    if (picker) {
      const selected = picker.value;
      put(picker, 'logs');
      if ([...picker.options].some(option => option.value === selected)) picker.value = selected;
      picker.dispatchEvent(new CustomEvent('brine:log-options'));
    }
  }

  // A failed read must not leave the last state presented as current.
  function markUnknown() {
    const mark = document.getElementById('stack-state');
    if (mark) mark.innerHTML = '<span class="ui-mark ui-mark-unknown" role="img" aria-label="Container inventory unavailable; the last state is unknown." data-tip="Container inventory unavailable; the last state is unknown."></span><span data-observed hidden></span>';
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
    if (button.matches(acts)) acted = button.matches(':focus-visible') ? { row: button.closest('li').id, name: button.textContent } : null;
  });
  document.addEventListener('htmx:afterRequest', event => { if (acted && event.detail.elt.matches(acts)) acted.done = true; });
  function refocus() {
    if (!acted?.done) return;
    const { row, name } = acted;
    acted = null;
    if (document.activeElement !== document.body) return;
    const buttons = [...document.getElementById(row)?.querySelectorAll(acts) || []];
    (buttons.find(button => button.textContent === name) || buttons[0])?.focus({ preventScroll: true });
  }

  inventory.addEventListener('htmx:afterSwap', () => { syncPage(); applyUsage(); applyLines(); refocus(); });
})();

// The Logs tab streams the stack's containers together, or one of them, and only while it is on screen. On a very wide
// window the same viewer stands beside the containers on the Overview, and goes back to its tab from there.
(() => {
  const picker = document.getElementById('stack-logs-container');
  const panel = document.getElementById('panel-Logs');
  if (!picker || !panel) return;
  const follow = document.getElementById('follow-toggle');
  // Following is a kind of live update: it starts as the browser's preference says.
  if (!BrineUI.live.read().enabled) follow.checked = false;
  let paused = false;
  const wide = matchMedia('(min-width: 1700px)');
  const aside = document.getElementById('stack-recent');
  const overview = document.getElementById('panel-Overview');

  // The viewer is one: it is moved, not made again, so its stream and what was chosen go along.
  function place() {
    const beside = wide.matches && !overview.hidden;
    const from = beside ? panel : aside, to = beside ? aside : panel;
    if (!from.firstElementChild) return;
    to.append(...from.childNodes);
    const box = document.getElementById('log-container');
    if (follow.checked) box.scrollTop = box.scrollHeight;
  }

  function show() {
    place();
    const none = !picker.options.length;
    document.getElementById('stack-logs').hidden = none;
    document.getElementById('stack-logs-none').hidden = !none;
    document.getElementById('container-logs').hidden = none;
    const seen = !panel.hidden || (wide.matches && !overview.hidden);
    if (!seen || document.hidden) {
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
  picker.addEventListener('brine:log-options', show);
  wide.addEventListener('change', show);
  document.addEventListener('brine:stack-tab-change', event => {
    if (event.detail.tab === 'Logs') fromAddress();
    queueMicrotask(show);
  });
  document.addEventListener('click', event => { if (event.target.closest('[data-open-logs]')) queueMicrotask(() => { fromAddress(); show(); }); });
  document.addEventListener('visibilitychange', show);
  // log-viewer.js is deferred after this script, and the tab may be open already.
  document.addEventListener('DOMContentLoaded', () => { fromAddress(); show(); }, { once: true });
})();
