// Stack Containers tab view: filter, state chips and grouping by service for large stacks,
// plus keeping the status line and tab count in step with the latest inventory read.
// The inventory is swapped by HTMX (live-updates.js), so the view state lives here and is
// re-applied after every swap. Nothing here changes server state.
(() => {
  const FLAT_PAGE = 25;
  const inventory = document.getElementById('stack-containers');
  const controls = document.getElementById('stack-containers-controls');
  if (!inventory || !controls) return;

  const filterInput = document.getElementById('stack-containers-filter');
  const chipButtons = [...controls.querySelectorAll('[data-ct-chip]')];
  const groupButtons = [...controls.querySelectorAll('[data-ct-group]')];
  let chip = 'all';
  let group = 'service';
  const open = new Set();      // service groups the user (or a problem) has opened
  const decided = new Set();   // groups whose default open state has been decided
  const showAll = new Set();   // "flat" or a service name

  const isRunning = row => row.dataset.running === '1';
  const isProblem = row => row.dataset.problem === '1';
  const matchesChip = row => chip === 'all' || (chip === 'problems' && isProblem(row)) || (chip === 'running' && isRunning(row)) || (chip === 'stopped' && !isRunning(row) && !isProblem(row));

  function syncChrome(root) {
    const stateTemplate = root.querySelector?.('template[data-inventory-statusline]');
    const slot = document.getElementById('stack-state');
    if (stateTemplate && slot) slot.innerHTML = stateTemplate.innerHTML;
    const data = root.querySelector?.('[data-inventory]');
    const tabCount = document.getElementById('tab-count-containers');
    const count = document.getElementById('stack-containers-count');
    if (tabCount) tabCount.textContent = data ? data.dataset.total : '';
    if (count) count.textContent = data ? data.dataset.total : '';
  }

  function applyFlat(view) {
    const rows = [...view.querySelectorAll('tr[data-ct-row]')];
    const query = filterInput.value.trim().toLowerCase();
    let matched = 0, shown = 0;
    for (const row of rows) {
      const match = matchesChip(row) && (!query || row.dataset.filterText.toLowerCase().includes(query));
      if (match) matched++;
      const visible = match && (showAll.has('flat') || shown < FLAT_PAGE);
      if (visible) shown++;
      row.hidden = !visible;
    }
    const more = view.querySelector('[data-ct-more="flat"]');
    if (more) {
      more.hidden = matched <= shown;
      const button = more.querySelector('button');
      if (button) button.textContent = `Show ${matched - shown} more`;
    }
    const none = view.querySelector('[data-ct-none]');
    if (none) none.hidden = matched > 0;
  }

  function applyGrouped(view) {
    for (const header of view.querySelectorAll('tr[data-ct-group-row]')) {
      const name = header.dataset.service;
      if (!decided.has(name)) { decided.add(name); if (Number(header.dataset.problems) > 0) open.add(name); }
      const expanded = open.has(name);
      header.setAttribute('aria-expanded', String(expanded));
      header.querySelector('[data-ct-toggle]')?.setAttribute('aria-expanded', String(expanded));
      const members = [...view.querySelectorAll('tr[data-ct-row].ui-row-member')].filter(row => row.dataset.service === name);
      const limit = showAll.has(name) ? Infinity : Math.max(Number(header.dataset.problems) + 4, 6);
      members.forEach((row, index) => { row.hidden = !expanded || index >= limit; });
      const more = [...view.querySelectorAll('tr[data-ct-more]')].find(row => row.dataset.ctMore === name);
      if (more) {
        const hiddenCount = members.length - Math.min(members.length, limit);
        more.hidden = !expanded || hiddenCount <= 0;
        const button = more.querySelector('button');
        if (button) button.textContent = `Show ${hiddenCount} more ${name}`;
      }
    }
  }

  function apply() {
    const data = inventory.querySelector('[data-inventory]');
    const large = Boolean(data && data.dataset.large === 'true');
    controls.hidden = !large;
    if (!large) return;
    for (const [key, field] of [['all', 'total'], ['problems', 'problems']]) controls.querySelector(`[data-ct-count="${key}"]`).textContent = data.dataset[field];
    const flatRows = [...inventory.querySelectorAll('[data-ct-view="flat"] tr[data-ct-row]')];
    controls.querySelector('[data-ct-count="running"]').textContent = flatRows.filter(isRunning).length;
    controls.querySelector('[data-ct-count="stopped"]').textContent = flatRows.filter(row => !isRunning(row) && !isProblem(row)).length;
    for (const button of chipButtons) button.setAttribute('aria-pressed', String(button.dataset.ctChip === chip));
    for (const button of groupButtons) button.setAttribute('aria-pressed', String(button.dataset.ctGroup === group));
    const grouped = group === 'service' && chip === 'all' && !filterInput.value.trim();
    const serviceView = inventory.querySelector('[data-ct-view="service"]');
    const flatView = inventory.querySelector('[data-ct-view="flat"]');
    if (serviceView) serviceView.hidden = !grouped;
    if (flatView) flatView.hidden = grouped;
    if (grouped && serviceView) applyGrouped(serviceView);
    else if (flatView) applyFlat(flatView);
  }

  filterInput.addEventListener('input', apply);
  for (const button of chipButtons) button.addEventListener('click', () => { chip = button.dataset.ctChip; apply(); });
  for (const button of groupButtons) button.addEventListener('click', () => { group = button.dataset.ctGroup; apply(); });

  function toggleGroup(header) {
    const name = header.dataset.service;
    if (open.has(name)) open.delete(name); else open.add(name);
    apply();
  }
  inventory.addEventListener('click', event => {
    const more = event.target.closest('[data-ct-show-all]');
    if (more) { showAll.add(more.dataset.ctShowAll); apply(); return; }
    const header = event.target.closest('tr[data-ct-group-row]');
    if (header && !event.target.closest('a')) toggleGroup(header);
  });
  // Space and the arrow keys expand a selected group row through app.js; follow its state.
  inventory.addEventListener('brine:row-toggle', event => {
    const header = event.target.closest('tr[data-ct-group-row]');
    if (!header) return;
    const name = header.dataset.service;
    if (event.detail.expanded) open.add(name); else open.delete(name);
    apply();
  });

  // A failed read (here or in live-updates.js) must not leave the last state presented as current.
  function markUnknown() {
    const slot = document.getElementById('stack-state');
    if (slot) slot.innerHTML = '<span class="ui-state"><span class="ui-mark ui-mark-unknown" aria-hidden="true"></span><span class="ui-word ui-word-unknown">Unavailable</span></span><span data-observed>state unknown</span><span class="ui-statusline-sep" aria-hidden="true">·</span><span class="stack-reason">Container inventory unavailable; the last state is unknown.</span>';
    for (const id of ['tab-count-containers', 'stack-containers-count']) { const el = document.getElementById(id); if (el) el.textContent = ''; }
  }
  new MutationObserver(() => {
    if (inventory.querySelector('[role="alert"]') && !inventory.querySelector('[data-inventory]')) markUnknown();
  }).observe(inventory, { childList: true });

  inventory.addEventListener('htmx:afterSwap', () => { syncChrome(inventory); apply(); });
  syncChrome(inventory);
  apply();
})();
