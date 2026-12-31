// Header attention count and attention rows. The count is read lazily after load with an
// authenticated GET so no page render waits on it, then refreshed at the browser's
// live-update cadence. It pauses while the tab is hidden or a dialog is open. A failed
// read leaves the previous count in place; it is never replaced by a zero.
(function () {
  const prefix = /^\(\d+\) /;
  let timer = 0;
  let loading = false;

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
    const p = BrineUI.live.read();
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
    document.addEventListener('brine:hidden-changed', load);
    document.addEventListener('visibilitychange', () => { if (document.visibilityState === 'visible') load(); });
    window.addEventListener('storage', event => { if (event.key === BrineUI.live.key || event.key === null) schedule(); });
  }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', start, { once: true });
  else start();

  // Attention rows open their target when clicked anywhere but on a control.
  document.addEventListener('click', event => {
    const row = event.target.closest?.('.ui-alert[data-href]');
    if (!row || event.target.closest('a, button, input, label, summary, time, .ui-menu-pop')) return;
    location.assign(row.dataset.href);
  });
})();
// Hiding a message (ui/hide-menu) and showing it again (data-show). The page sends the keys or IDs, and Brine stores
// its own reading of what they name. What the page lists is then read again, and the focus goes on to the next row.
(function () {
  const route = '/web/attention/hidden';
  const controls = '#main-content :is([data-hide], [data-show])';
  const open = '#attention-queue [data-hide-keys]:not([hidden])';
  let wanted = []; // IDs that the focus may go to, the best first
  let sending = false;
  let held = false; // a read of the queue that waits for a menu to close

  // Where the focus goes once a row has gone: the next one, else the one before, else what leads to the hidden.
  function after(control) {
    const row = control.closest('li, .ui-alert, .stack-part');
    const all = [...document.querySelectorAll(controls)];
    const at = all.indexOf(control);
    const other = el => !row?.contains(el) && el.id;
    return [...all.slice(at + 1).filter(other), ...all.slice(0, at).filter(other).reverse()].map(el => el.id)
      .concat('alerts-hidden', 'hidden-heading', 'show-backup', 'hide-backup');
  }

  function focus() {
    if (!wanted.length || (document.activeElement && document.activeElement !== document.body)) return;
    const next = wanted.map(id => document.getElementById(id)).find(el => el?.getClientRects().length)
      || document.querySelector('#main-content h1 button, #main-content h1');
    if (!next) return;
    if (next.matches('h1')) next.tabIndex = -1;
    next.focus();
  }
  function moveTo(ids) {
    wanted = ids;
    document.activeElement?.blur();
    focus();
  }

  async function redraw() {
    document.body.dispatchEvent(new CustomEvent('brine:hidden-changed', { bubbles: true }));
    document.querySelector('[data-stack-backups] .ui-live[hx-get]')?.click();
    const queue = document.getElementById('attention-queue');
    if (!queue) return;
    const response = await fetch(location.href, { credentials: 'same-origin', cache: 'no-store', headers: { Accept: 'text/html' } });
    if (!response.ok) return;
    const page = new DOMParser().parseFromString(await response.text(), 'text/html');
    const next = page.getElementById('attention-queue');
    if (!next || !queue.isConnected) return;
    queue.replaceWith(next);
    const count = document.getElementById('attention-count');
    if (count) count.textContent = page.getElementById('attention-count')?.textContent ?? count.textContent;
    window.htmx.process(next);
    window.brineFormatTimes?.(next);
    focus();
  }

  async function send(fields) {
    if (sending) return null;
    sending = true;
    try {
      const response = await fetch(route, { method: 'POST', credentials: 'same-origin', headers: brineHeaders(), body: new URLSearchParams(fields) });
      if (response.ok) return await response.json();
      showToast((await response.text()).trim() || 'That did not work.', 'error');
    } catch (_) {
      showToast('Brine did not answer, so it is not known whether anything changed.', 'error');
    } finally { sending = false; }
    redraw();
    return null;
  }

  // The row goes at once; what is read again says the rest.
  function remove(control) {
    const row = control.closest('.hide-each > li, .ui-alert');
    if (row && !control.closest('[data-stack-backups]')) row.remove();
  }

  async function hide(item) {
    const menu = item.closest('[data-hide-keys]');
    const button = document.querySelector(`[aria-controls="${CSS.escape(menu.id)}"]`);
    const next = after(button), id = button.id;
    button.click(); // closes the menu
    const answer = await send([['for', item.dataset.hideFor], ...menu.dataset.hideKeys.split(' ').map(key => ['key', key])]);
    if (!answer) return;
    remove(button);
    let undo;
    const box = showToast(answer.says, 'success', '', {
      label: 'Undo',
      press: async () => {
        if (!await send([['for', 'show'], ...answer.ids.map(one => ['id', one])])) return;
        moveTo([id, ...next]);
        redraw();
      },
      leaves: () => { if (document.activeElement === undo) moveTo(next); },
    });
    undo = box.querySelector('button');
    // Undo is where the focus is, for the keyboard; leaving it goes back into the page.
    undo.addEventListener('keydown', event => {
      if (event.key !== 'Tab' && event.key !== 'Escape') return;
      event.preventDefault();
      moveTo(next);
    });
    wanted = next;
    undo.focus();
    redraw();
  }

  async function show(button) {
    const next = after(button);
    if (!await send([['for', 'show'], ...button.dataset.show.split(' ').map(id => ['id', id])])) return;
    remove(button);
    moveTo(next);
    redraw();
  }

  document.addEventListener('click', event => {
    const item = event.target.closest?.('[data-hide-for]');
    if (item) { hide(item); return; }
    const button = event.target.closest?.('[data-show]');
    if (button) show(button);
    // A menu has closed: the queue that was not drawn over it is read again.
    if (held) queueMicrotask(() => { if (held && !document.querySelector(open)) { held = false; redraw(); } });
  });
  document.addEventListener('keydown', event => {
    if (event.key !== 'Escape' || !held) return;
    setTimeout(() => { if (held && !document.querySelector(open)) { held = false; redraw(); } });
  });
  document.addEventListener('htmx:beforeSwap', event => {
    if (event.detail.target?.id !== 'attention-queue' || !document.querySelector(open)) return;
    event.detail.shouldSwap = false;
    held = true;
  });
  // What is read again takes the focus with it, and it is put back.
  document.addEventListener('htmx:afterSettle', () => setTimeout(focus));
  for (const type of ['pointerdown', 'keydown']) {
    document.addEventListener(type, () => { if (!sending) wanted = []; }, true);
  }
})();
