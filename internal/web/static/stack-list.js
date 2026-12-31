// The Dashboard and Stacks: #stack-inventory is read by HTMX when the page opens and again while
// it is visible, following Live Updates. This file keeps what the reader has done across those
// reads (filter, chip, sort, open parts), switches between list and table, and marks what is
// shown as old when a read fails. Nothing here changes server state.

// No poll while the tab is hidden or a dialog is being read: it would also take the focus that
// closing the dialog gives back. Every offered interval is a multiple of the trigger's 5s.
let stacksReadAt = 0;
function stackPollAllowed() {
  // Nor while a Hide menu is open, which a read would take the focus from.
  if (document.hidden || document.querySelector('dialog[open], [data-hide-keys]:not([hidden])')) return false;
  const { enabled, interval } = BrineUI.live.read();
  return enabled && Date.now() - stacksReadAt >= interval * 1000 - 1000;
}

(() => {
  const root = document.getElementById('stack-inventory');
  if (!root) return;
  const toolbar = document.querySelector('[data-stack-toolbar]');
  const page = toolbar ? 'stacks' : 'dashboard';
  const errorBox = document.getElementById('stack-region-error');
  const filter = toolbar?.querySelector('input[data-filter]');
  const chips = toolbar ? [...toolbar.querySelectorAll('[data-stack-chip]')] : [];
  let chip = 'all';
  let sort = null; // as the server sent them: the worst first
  let last = null;

  const list = () => root.querySelector('[data-stack-list]');

  // ------------------------------------------------------------ sort

  const numeric = { deployed: true };
  function sortRows() {
    const table = root.querySelector('table.ui-tv');
    if (!table) return;
    const heads = [...table.querySelectorAll('th button[data-sort]')];
    if (!heads.some(b => b.dataset.sort === sort?.key)) sort = null;
    for (const button of heads) button.closest('th').setAttribute('aria-sort', button.dataset.sort === sort?.key ? (sort.dir > 0 ? 'ascending' : 'descending') : 'none');
    if (!sort) return;
    const column = heads.find(b => b.dataset.sort === sort.key).closest('th').cellIndex;
    // Gathered by group, each group's rows sort among themselves.
    for (const body of [...table.tBodies].filter(body => !body.hasAttribute('data-group-head'))) sortBody(body, column);
  }

  function sortBody(body, column) {
    const rows = [...body.rows];
    const value = (row, i) => row.cells[i].dataset.v || '';
    const sorted = [...rows].sort((a, b) => {
      const x = value(a, column), y = value(b, column);
      const order = numeric[sort.key] ? Number(x) - Number(y) : x.localeCompare(y);
      return order * sort.dir || value(a, 0).localeCompare(value(b, 0));
    });
    if (sorted.every((row, i) => row === rows[i])) return;
    const focused = document.activeElement;
    body.append(...sorted);
    if (body.contains(focused)) focused.focus({ preventScroll: true });
  }

  // ------------------------------------------------------------ filter and chips

  function apply() {
    const stacks = list();
    sortRows();
    if (!toolbar) return;
    for (const part of toolbar.querySelectorAll('.ui-filter, .ui-chips, .ui-view')) part.hidden = !stacks && !root.querySelector('.ui-lines-wait');
    if (!stacks) return;
    const total = Number(stacks.dataset.total);
    filter.placeholder = `Filter ${total} stack${total === 1 ? '' : 's'}`;
    for (const button of chips) {
      const key = button.dataset.stackChip;
      const count = key === 'all' ? total : Number(stacks.dataset[key]);
      button.querySelector('[data-chip-count]').textContent = String(count);
      button.hidden = key !== 'all' && key !== chip && !count;
      button.setAttribute('aria-pressed', String(key === chip));
    }
    const query = filter.value.trim().toLowerCase();
    let shown = 0;
    for (const row of stacks.querySelectorAll('[data-stack]')) {
      const match = (chip === 'all' || row.dataset.tags.split(' ').includes(chip)) && (!query || row.dataset.text.toLowerCase().includes(query));
      row.hidden = !match;
      if (match) shown++;
    }
    const filtering = chip !== 'all' || query !== '';
    for (const head of stacks.querySelectorAll('[data-group-head]')) {
      const body = head.nextElementSibling;
      head.hidden = body.hidden = filtering && !body.querySelector('[data-stack]:not([hidden])');
    }
    stacks.querySelector('[data-stack-nomatch]').hidden = shown > 0;
  }

  // ------------------------------------------------------------ groups

  // Which group is shown and whether the list is gathered by group are in the page address, as
  // the host is, and in cookies for an address without them.
  function groupChoice(name, value) {
    document.cookie = `brine-stack-${name}=${value}; Path=/; Max-Age=31536000; SameSite=Strict`;
    const url = new URL(location.href);
    url.searchParams.set(name, value);
    location.assign(url);
  }
  toolbar?.querySelector('[data-stack-group]')?.addEventListener('change', event => groupChoice('group', event.target.value));
  toolbar?.querySelector('[data-stack-gather]')?.addEventListener('click', event => groupChoice('gather', event.currentTarget.getAttribute('aria-pressed') === 'true' ? '0' : '1'));

  filter?.addEventListener('input', apply);
  for (const button of chips) button.addEventListener('click', () => { chip = button.dataset.stackChip; apply(); });

  // ------------------------------------------------------------ reading

  // The first answer does not wait for a slow host. A page that already shows something asks
  // for all of it, and one that shows a host as being read asks once more.
  let quick = true;
  function reread() {
    quick = true;
    last = null;
    htmx.trigger(root, 'htmx:abort');
    htmx.trigger(root, 'refresh-stacks');
  }

  function failed() {
    last = null;
    root.setAttribute('data-stale', '');
    const template = document.getElementById('stacks-request-error');
    if (errorBox && !errorBox.childElementCount) {
      errorBox.append(template.content.cloneNode(true));
    }
    // Nothing was ever shown: the loading rows must not stay.
    root.querySelector('.ui-lines-wait')?.remove();
    const headline = root.querySelector('.ui-head-title');
    if (headline) headline.textContent = list() ? 'Not refreshed, may be old' : 'Not readable';
  }

  const own = event => event.detail.elt === root;
  root.addEventListener('htmx:configRequest', event => {
    if (own(event) && !quick) event.detail.headers['X-Brine-Wait'] = 'all';
  });
  root.addEventListener('htmx:beforeRequest', event => { if (own(event)) stacksReadAt = Date.now(); });
  setInterval(() => { if (stackPollAllowed()) htmx.trigger(root, 'refresh-stacks'); }, 5000);
  root.addEventListener('htmx:beforeSwap', event => {
    if (event.detail.target !== root) return;
    const url = event.detail.xhr.responseURL;
    if (url && new URL(url).pathname === '/login') {
      event.detail.shouldSwap = false;
      failed();
      return;
    }
    if (event.detail.xhr.status !== 200) return;
    // A read that was under way when a Hide menu opened waits for the next one.
    if (root.querySelector('[data-hide-keys]:not([hidden])')) {
      event.detail.shouldSwap = false;
      return;
    }
    errorBox?.replaceChildren();
    root.removeAttribute('data-stale');
    // The same answer again is left alone, so nothing under the reader moves.
    if (event.detail.serverResponse === last) {
      event.detail.shouldSwap = false;
      return;
    }
    last = event.detail.serverResponse;
  });
  root.addEventListener('htmx:afterSwap', event => {
    if (event.detail.target !== root) return;
    apply();
    quick = false;
    if (root.querySelector('[data-still-reading]')) setTimeout(() => htmx.trigger(root, 'refresh-stacks'), 0);
  });
  root.addEventListener('htmx:sendError', event => { if (own(event)) failed(); });
  root.addEventListener('htmx:responseError', event => { if (own(event)) failed(); });

  document.addEventListener('brine:hidden-changed', reread);
  document.addEventListener('click', event => {
    if (event.target.closest('[data-refresh]')) { reread(); return; }
    const head = event.target.closest('th button[data-sort]');
    if (head) {
      // Up, down, and back to the worst first.
      const again = sort?.key === head.dataset.sort;
      const worstFirst = again && sort.dir < 0;
      sort = worstFirst ? null : { key: head.dataset.sort, dir: again ? -1 : 1 };
      if (worstFirst) reread(); else sortRows();
      return;
    }
    const choice = event.target.closest('[data-view-choice]');
    if (choice) {
      const view = choice.dataset.viewChoice;
      document.cookie = `brine-view-${page}=${view}; Path=/; Max-Age=31536000; SameSite=Strict`;
      for (const button of document.querySelectorAll('[data-view-choice]')) button.setAttribute('aria-pressed', String(button.dataset.viewChoice === view));
      reread();
      return;
    }
    // A row opens its stack. Links, buttons, the relative time and selected text keep their own behaviour.
    const row = event.target.closest('[data-stack][data-href]');
    if (!row || event.defaultPrevented || event.target.closest('a, button, time, summary, input, label, .ui-menu-pop') || String(getSelection())) return;
    location.assign(row.dataset.href);
  });

  apply();
})();
