// Stacks list behaviour: filter, state chips, column choice, row expansion and row click.
// The inventory is swapped by HTMX every few seconds, so the filter, chip and expanded rows
// live here and are re-applied after every swap. Nothing here changes server state.
(() => {
  const COLS_KEY = 'brine-stacks-columns';
  const DEFAULT_COLS = { services: true, source: true, target: true, updated: true, revision: false, engine: false, created: false, lastop: false };
  const inventory = document.getElementById('stack-inventory');
  const toolbar = document.querySelector('[data-stack-toolbar]');
  if (!inventory || !toolbar) return;

  const filterInput = toolbar.querySelector('input[data-filter]');
  const chips = [...toolbar.querySelectorAll('[data-stack-chip]')];
  const menu = toolbar.querySelector('[data-stack-columns]');
  const heading = document.querySelector('[data-stack-count]');
  const styleEl = document.createElement('style');
  document.head.append(styleEl);

  let chip = 'all';
  const expanded = new Set();

  function storedColumns() {
    try {
      const value = JSON.parse(localStorage.getItem(COLS_KEY));
      return value && typeof value === 'object' ? { ...DEFAULT_COLS, ...value } : { ...DEFAULT_COLS };
    } catch (_) { return { ...DEFAULT_COLS }; }
  }
  let columns = storedColumns();

  function applyColumns() {
    const hidden = Object.keys(DEFAULT_COLS).filter(key => !columns[key]);
    styleEl.textContent = hidden.map(key => `#stack-inventory [data-col="${key}"] { display: none; }`).join('\n');
    for (const box of menu.querySelectorAll('[data-col-toggle]')) box.checked = Boolean(columns[box.dataset.colToggle]);
  }
  menu.addEventListener('change', event => {
    const box = event.target.closest('[data-col-toggle]');
    if (!box) return;
    columns[box.dataset.colToggle] = box.checked;
    try { localStorage.setItem(COLS_KEY, JSON.stringify(columns)); } catch (_) { /* applied for this tab only */ }
    applyColumns();
  });
  window.addEventListener('storage', event => {
    if (event.key !== COLS_KEY && event.key !== null) return;
    columns = storedColumns();
    applyColumns();
  });
  document.addEventListener('click', event => {
    if (menu.open && !menu.contains(event.target)) menu.open = false;
  });
  menu.addEventListener('keydown', event => {
    if (event.key === 'Escape' && menu.open) { menu.open = false; menu.querySelector('summary').focus(); event.stopPropagation(); }
  });

  const rows = () => [...inventory.querySelectorAll('tr[data-stack-name]')];
  const detail = row => document.getElementById(row.dataset.expandTarget);

  function setExpanded(row, open) {
    const target = detail(row);
    row.setAttribute('aria-expanded', String(open));
    const toggle = row.querySelector('[data-expand-toggle]');
    if (toggle) toggle.setAttribute('aria-expanded', String(open));
    if (target) target.hidden = !open;
    if (open) expanded.add(row.dataset.stackName); else expanded.delete(row.dataset.stackName);
  }

  function apply() {
    const table = inventory.querySelector('[data-stack-table]');
    const has = Boolean(table);
    toolbar.hidden = !has;
    if (heading) heading.textContent = has ? table.dataset.total : '';
    if (!has) return;
    for (const key of ['running', 'attention', 'stopped']) toolbar.querySelector(`[data-chip-count="${key}"]`).textContent = table.dataset[key];
    toolbar.querySelector('[data-chip-count="all"]').textContent = table.dataset.total;
    for (const button of chips) button.setAttribute('aria-pressed', String(button.dataset.stackChip === chip));
    const query = filterInput.value.trim().toLowerCase();
    let shown = 0;
    for (const row of rows()) {
      const match = (chip === 'all' || row.dataset.chip === chip) && (!query || row.dataset.filterText.toLowerCase().includes(query));
      row.hidden = !match;
      const open = expanded.has(row.dataset.stackName);
      setExpanded(row, open);
      const target = detail(row);
      if (target) target.hidden = !match || !open;
      if (match) shown++;
    }
    const none = inventory.querySelector('[data-stack-nomatch]');
    if (none) none.hidden = shown > 0;
    const summary = inventory.querySelector('[data-stack-summary]');
    if (summary) {
      const total = Number(table.dataset.total);
      summary.textContent = shown === total ? `${total} stack${total === 1 ? '' : 's'}` : `${shown} of ${total} stacks shown`;
    }
  }

  filterInput.addEventListener('input', apply);
  for (const button of chips) {
    button.addEventListener('click', () => { chip = button.dataset.stackChip; apply(); });
  }
  document.getElementById('stack-refresh')?.addEventListener('click', () => htmx.trigger(inventory, 'refresh-stacks'));

  // Keyboard expansion goes through app.js (space, arrows); keep our set in step with it.
  inventory.addEventListener('brine:row-toggle', event => {
    const row = event.target.closest('tr[data-stack-name]');
    if (!row) return;
    const open = event.detail.expanded;
    row.querySelector('[data-expand-toggle]')?.setAttribute('aria-expanded', String(open));
    if (open) expanded.add(row.dataset.stackName); else expanded.delete(row.dataset.stackName);
  });

  inventory.addEventListener('click', event => {
    const toggle = event.target.closest('[data-expand-toggle]');
    if (toggle) {
      const row = toggle.closest('tr[data-stack-name]');
      setExpanded(row, row.getAttribute('aria-expanded') !== 'true');
      return;
    }
    const row = event.target.closest('tr[data-href]');
    if (!row || event.defaultPrevented) return;
    // Links, buttons, the relative time (it reveals the exact time) and selected text keep their own behaviour.
    if (event.target.closest('a, button, time, summary, input, label, .ui-row-actions') || String(getSelection())) return;
    location.assign(row.dataset.href);
  });

  inventory.addEventListener('htmx:afterSwap', apply);
  applyColumns();
  apply();
})();
