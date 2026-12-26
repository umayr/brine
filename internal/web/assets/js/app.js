// Keyboard layer and command palette for the app shell. One vanilla module, bundled by
// esbuild into static/vendor/app.js. Markup lives in templates/layout.html; this file adds
// behaviour only. Nothing here mutates server state: the palette navigates or clicks a
// control the page already exposes (data-palette-action).

import './bar.js';
import './tip.js';
import { toggle } from './opens.js';
import './highlight.js';

const $ = (selector, root = document) => root.querySelector(selector);
const $$ = (selector, root = document) => Array.from(root.querySelectorAll(selector));
const isVisible = el => !el.hidden && !el.closest('[hidden]') && el.getClientRects().length > 0;

const palette = $('#palette');
const input = $('#palette-input');
const list = $('#palette-list');
const status = $('#palette-status');
const keysDialog = $('#keys-dialog');
const hint = $('#chord-hint');

// ---------------------------------------------------------------- page structure

// Keys that are never typed into a field must not fire inside one, nor inside the code
// editor or console, which own their own key handling.
const TYPING = 'input, textarea, select, [contenteditable]:not([contenteditable="false"]), .cm-editor, .xterm';
const inTyping = target => Boolean(target?.closest?.(TYPING));
const anyDialogOpen = () => Boolean($('dialog[open]'));
// Controls keep their native Enter/Space behaviour.
const onControl = target => Boolean(target?.closest?.('a[href], button, summary, [role="tab"], [role="button"], label'));

function hostsHref() {
  return $('.ui-shell-nav a[data-nav="hosts"]')?.getAttribute('href') || '';
}

// ---------------------------------------------------------------- list rows

let selectedKey = '';
const rowKey = row => row.id || row.dataset.href || '';
const rows = () => $$('[data-row]').filter(isVisible);
const selectedRow = () => rows().find(row => row.getAttribute('aria-selected') === 'true') || null;

function selectRow(row) {
  for (const other of $$('[data-row][aria-selected="true"]')) if (other !== row) other.removeAttribute('aria-selected');
  if (!row) { selectedKey = ''; return; }
  row.setAttribute('aria-selected', 'true');
  selectedKey = rowKey(row);
  row.scrollIntoView({ block: 'nearest' });
}

function moveRow(step) {
  const all = rows();
  if (!all.length) return false;
  const current = all.indexOf(selectedRow());
  const next = current < 0 ? (step > 0 ? 0 : all.length - 1) : Math.min(all.length - 1, Math.max(0, current + step));
  selectRow(all[next]);
  return true;
}

function rowHref(row) {
  return row.dataset.href || row.querySelector('a[href]')?.getAttribute('href') || '';
}

function expandControl(row) {
  if (!row?.hasAttribute('data-expand-target')) return row && $('.ui-opens-row', row);
  return row.hasAttribute('aria-expanded') ? row : $('[aria-expanded]', row);
}

function toggleRow(row, force) {
  const control = expandControl(row);
  if (!control) return false;
  const next = force ?? control.getAttribute('aria-expanded') !== 'true';
  if (control.getAttribute('aria-expanded') === String(next)) return true;
  if (control.matches('.ui-opens')) { toggle(control, next); return true; }
  control.setAttribute('aria-expanded', String(next));
  const target = row.dataset.expandTarget && document.getElementById(row.dataset.expandTarget);
  if (target) target.hidden = !next;
  row.dispatchEvent(new CustomEvent('brine:row-toggle', { bubbles: true, detail: { expanded: next } }));
  return true;
}

// Lists refresh by swapping rows; keep the selection on the same row.
document.addEventListener('htmx:afterSwap', () => {
  if (!selectedKey) return;
  const row = rows().find(candidate => rowKey(candidate) === selectedKey);
  if (row) row.setAttribute('aria-selected', 'true');
  else selectedKey = '';
});

// A swap that replaces or disables the focused control would leave the keyboard
// at the top of the page. The control that answers to the same name takes it, or
// the region that was swapped.
const held = new WeakMap();
const nameOf = el => el.getAttribute('aria-label') || el.getAttribute('name') || el.textContent.trim();
document.addEventListener('htmx:beforeRequest', event => {
  const { elt, target, xhr } = event.detail;
  // The list of containers is not read again while it holds the focus, and gives it back itself.
  if (elt.matches('[data-stack-container-action]')) return;
  const active = document.activeElement;
  if (active && active !== document.body && (elt.contains(active) || target?.contains(active))) held.set(xhr, active);
});
document.addEventListener('htmx:afterSettle', event => {
  const { target, xhr } = event.detail;
  const was = held.get(xhr);
  if (!was || !target?.isConnected) return;
  held.delete(xhr);
  // After whatever else moves the focus on this swap.
  setTimeout(() => {
    if (document.activeElement && document.activeElement !== document.body) return;
    const again = was.isConnected ? was : $$(was.tagName, target).find(el => nameOf(el) === nameOf(was) && !el.disabled);
    if (!again && !target.hasAttribute('tabindex')) target.tabIndex = -1;
    (again || target).focus({ preventScroll: true });
  });
});

// Static lists (Snippets, Networks & volumes): <input data-filter data-filter-rows="#container"
// data-filter-empty="#message"> hides the container's [data-row] rows that do not contain the text.
for (const input of $$('input[data-filter][data-filter-rows]')) {
  const scope = $(input.dataset.filterRows);
  const empty = input.dataset.filterEmpty && $(input.dataset.filterEmpty);
  if (!scope) continue;
  input.addEventListener('input', () => {
    const query = input.value.trim().toLowerCase();
    let shown = 0;
    for (const row of $$('[data-row]', scope)) {
      row.hidden = Boolean(query) && !row.textContent.toLowerCase().includes(query);
      if (!row.hidden) shown += 1;
    }
    if (empty) empty.hidden = !query || shown > 0;
  });
}

// ---------------------------------------------------------------- page actions

const enabled = el => !el.disabled && el.getAttribute('aria-disabled') !== 'true';
function pageActions() {
  return $$('[data-palette-action]').filter(el => el.dataset.paletteAction && enabled(el) && (isVisible(el) || el.closest('.ui-sheet')));
}

// A second place for an action, such as Update now beside what waits.
document.addEventListener('click', event => {
  const press = event.target.closest?.('[data-press]');
  if (press) document.getElementById(press.dataset.press)?.click();
});

// Ahead of the button's own handlers: pressing one that is off says why.
document.addEventListener('click', event => {
  const button = event.target.closest?.('[data-idle]');
  if (!button) return;
  event.preventDefault();
  event.stopImmediatePropagation();
  window.showToast?.(button.dataset.idle);
}, true);

// A live region says only what changes, so what the page was loaded with is kept from
// screen readers for a moment. Nothing moves on the page.
for (const part of $$('#main-content :is([role="alert"], .ui-alert[role="status"]):not([hidden]) > :not([aria-hidden])')) {
  part.setAttribute('aria-hidden', 'true');
  setTimeout(() => part.removeAttribute('aria-hidden'), 100);
}

// ---------------------------------------------------------------- an ordered choice

// The ticked rows of a [data-order] list are what is chosen, in their order, above the rest.
const ticked = li => li.querySelector('input').checked;
function markEnds(list) {
  const chosen = [...list.children].filter(ticked);
  chosen.forEach((li, i) => {
    li.querySelector('[value="up"]').setAttribute('aria-disabled', String(i === 0));
    li.querySelector('[value="down"]').setAttribute('aria-disabled', String(i === chosen.length - 1));
  });
}
document.addEventListener('change', event => {
  const li = event.target.closest?.('[data-order] > li');
  if (!li) return;
  const list = li.parentElement;
  const last = [...list.children].filter(other => other !== li && ticked(other)).at(-1);
  if (last) last.after(li);
  else list.prepend(li);
  event.target.focus();
  markEnds(list);
});
document.addEventListener('click', event => {
  const button = event.target.closest?.('[data-order] button');
  if (!button || button.getAttribute('aria-disabled') === 'true') return;
  const li = button.closest('li');
  if (button.value === 'up') li.previousElementSibling?.before(li);
  else li.nextElementSibling?.after(li);
  button.focus();
  markEnds(li.parentElement);
});
$$('[data-order]').forEach(markEnds);

// ------------------------------------------------- the Settings menu on a narrow screen

const settingsToggle = $('[data-settings-menu]');
if (settingsToggle) {
  settingsToggle.addEventListener('click', () => settingsToggle.setAttribute('aria-expanded', String(settingsToggle.getAttribute('aria-expanded') !== 'true')));
  settingsToggle.parentElement.addEventListener('keydown', event => {
    if (event.key !== 'Escape' || settingsToggle.getAttribute('aria-expanded') !== 'true') return;
    event.preventDefault();
    settingsToggle.setAttribute('aria-expanded', 'false');
    settingsToggle.focus();
  });
}

// ---------------------------------------------------------------- shortcuts dialog

function openKeys() {
  if (!keysDialog || keysDialog.open) return;
  if (palette?.open) palette.close();
  keysDialog.showModal();
}
$$('[data-keys-close]').forEach(button => button.addEventListener('click', () => keysDialog.close()));

// ---------------------------------------------------------------- chords

const CHORD_HINT = [['d', 'dashboard'], ['s', 'stacks'], ['c', 'containers'], ['i', 'images'], ['h', 'hosts'], ['y', 'activity'], [',', 'settings']];
// The navigation's own links keep the host filter; a shortcut goes where they go.
const navHref = path => $(`.ui-shell-nav a[data-nav-to="${path}"]`)?.getAttribute('href') || path;
const chordTargets = () => ({ d: navHref('/'), s: navHref('/stacks'), c: navHref('/containers'), i: navHref('/images'), h: hostsHref() || undefined,y: $('a[href="/activity"]') ? '/activity' : undefined, ',': '/settings' });
let chordTimer = 0;
let chordActive = false;

function showChord(on) {
  chordActive = on;
  clearTimeout(chordTimer);
  if (!hint) return;
  hint.hidden = !on;
  if (!on) return;
  const targets = chordTargets();
  const parts = [];
  const lead = document.createElement('span');
  const g = document.createElement('kbd');
  g.className = 'ui-kbd';
  g.textContent = 'g';
  lead.append(g, ' then');
  parts.push(lead);
  for (const [key, label] of CHORD_HINT) {
    if (!targets[key]) continue;
    const item = document.createElement('span');
    const cap = document.createElement('kbd');
    cap.className = 'ui-kbd';
    cap.textContent = key;
    item.append(cap, ' ' + label);
    parts.push(item);
  }
  hint.replaceChildren(...parts);
  chordTimer = setTimeout(() => showChord(false), 1500);
}

// ---------------------------------------------------------------- command palette

const GROUPS = ['Actions on this page', 'Go to', 'Stacks', 'Containers', 'Settings', 'Help'];
const EMPTY_QUERY_CAP = { Stacks: 8, Containers: 8 };
const RESULT_CAP = 80;

let data = null; // last /web/palette payload for this open
let paletteState = 'idle'; // loading | ready | failed | expired
let openSeq = 0;
let items = [];
let selected = 0;

function fallbackPages() {
  return $$('.ui-shell-nav a, .ui-shell-more a').map(a => ({ label: a.textContent.trim(), href: a.getAttribute('href'), group: 'Go to' }));
}

function buildItems(query) {
  const all = [];
  for (const el of pageActions()) {
    all.push({ group: 'Actions on this page', label: el.dataset.paletteAction, keys: el.dataset.key ? [el.dataset.key] : [], run: () => el.click() });
  }
  const actionLabels = new Set(all.map(item => item.label));
  for (const page of data?.pages || fallbackPages()) {
    if (actionLabels.has(page.label)) continue; // the page's own action already covers it
    all.push({ group: page.group, label: page.label, keys: page.keys || [], href: page.href });
  }
  for (const stack of data?.stacks || []) all.push({ group: 'Stacks', label: stack.name, sub: stack.state, href: stack.href });
  for (const container of data?.containers || []) all.push({ group: 'Containers', label: container.name, sub: [container.stack, container.host].filter(Boolean).join(' · '), href: container.href });
  // No key hints at phone width or on touch.
  const hints = !matchMedia('(max-width: 680px), (hover: none)').matches;
  if (hints) all.push({ group: 'Help', label: 'Keyboard shortcuts', keys: ['?'], run: openKeys });

  const terms = query.toLowerCase().split(/\s+/).filter(Boolean);
  const seen = {};
  return all
    .filter(item => {
      const haystack = `${item.label} ${item.sub || ''} ${item.group}`.toLowerCase();
      if (!terms.every(term => haystack.includes(term))) return false;
      if (!terms.length && EMPTY_QUERY_CAP[item.group]) {
        seen[item.group] = (seen[item.group] || 0) + 1;
        return seen[item.group] <= EMPTY_QUERY_CAP[item.group];
      }
      return true;
    })
    .sort((a, b) => GROUPS.indexOf(a.group) - GROUPS.indexOf(b.group))
    .slice(0, RESULT_CAP);
}

function note(text) {
  const li = document.createElement('li');
  li.setAttribute('role', 'presentation');
  li.className = 'ui-palette-group';
  li.textContent = text;
  return li;
}

function renderPalette() {
  items = buildItems(input.value);
  selected = Math.min(selected, Math.max(0, items.length - 1));
  const nodes = [];
  let group = '';
  items.forEach((item, index) => {
    if (item.group !== group) {
      group = item.group;
      const heading = document.createElement('li');
      heading.setAttribute('role', 'presentation');
      heading.className = 'ui-palette-group';
      heading.textContent = group;
      nodes.push(heading);
    }
    const li = document.createElement('li');
    li.className = 'ui-palette-item';
    li.id = `palette-option-${index}`;
    li.setAttribute('role', 'option');
    li.setAttribute('aria-selected', String(index === selected));
    li.dataset.index = String(index);
    const label = document.createElement('span');
    label.textContent = item.label;
    li.append(label);
    if (item.sub) {
      const sub = document.createElement('span');
      sub.className = 'ui-palette-sub';
      sub.textContent = item.sub;
      li.append(sub);
    }
    if (item.keys?.length) {
      const right = document.createElement('span');
      right.className = 'ui-palette-right';
      for (const key of item.keys) {
        const cap = document.createElement('kbd');
        cap.className = 'ui-kbd';
        cap.textContent = key;
        right.append(cap);
      }
      li.append(right);
    }
    nodes.push(li);
  });
  if (!items.length) nodes.push(note('No matches'));
  if (paletteState === 'loading') nodes.push(note('Loading stacks and containers…'));
  if (paletteState === 'failed') nodes.push(note('Stacks and containers could not be loaded. Pages and page actions still work.'));
  if (paletteState === 'expired') nodes.push(note('Session expired. Reload the page to sign in again.'));
  for (const name of data?.unavailable || []) nodes.push(note(`${name[0].toUpperCase()}${name.slice(1)} unavailable. The list could not be read, so it may not be empty.`));
  list.replaceChildren(...nodes);
  const active = items.length ? `palette-option-${selected}` : '';
  if (active) input.setAttribute('aria-activedescendant', active);
  else input.removeAttribute('aria-activedescendant');
  $('[aria-selected="true"]', list)?.scrollIntoView({ block: 'nearest' });
  status.textContent = items.length ? `${items.length} results` : 'No results';
}

async function openPalette() {
  if (!palette || palette.open) return;
  if (keysDialog?.open) keysDialog.close();
  else if (anyDialogOpen()) return; // never stack over a confirmation or form
  input.value = '';
  selected = 0;
  data = null;
  paletteState = 'loading';
  const seq = ++openSeq;
  renderPalette();
  palette.showModal();
  input.focus();
  try {
    const response = await fetch('/web/palette', { headers: { Accept: 'application/json' }, credentials: 'same-origin', cache: 'no-store' });
    if (response.status === 401) throw Object.assign(new Error('expired'), { expired: true });
    if (!response.ok) throw new Error(`palette ${response.status}`);
    const payload = await response.json();
    if (seq !== openSeq) return;
    data = payload;
    paletteState = 'ready';
  } catch (error) {
    if (seq !== openSeq) return;
    paletteState = error.expired ? 'expired' : 'failed';
  }
  renderPalette();
}

function runItem(index) {
  const item = items[index];
  if (!item) return;
  palette.close();
  if (item.href) location.assign(navHref(item.href));
  else if (item.run) setTimeout(item.run, 0);
}

function movePalette(step) {
  if (!items.length) return;
  selected = Math.min(items.length - 1, Math.max(0, selected + step));
  renderPalette();
}

if (palette) {
  input.addEventListener('input', () => { selected = 0; renderPalette(); });
  input.addEventListener('keydown', event => {
    if (event.key === 'ArrowDown') { event.preventDefault(); movePalette(1); }
    else if (event.key === 'ArrowUp') { event.preventDefault(); movePalette(-1); }
    else if (event.key === 'Enter' && !event.isComposing) { event.preventDefault(); runItem(selected); }
  });
  list.addEventListener('click', event => {
    const option = event.target.closest('[role="option"]');
    if (option) runItem(Number(option.dataset.index));
  });
  palette.addEventListener('close', () => { openSeq++; });
  $$('[data-palette-open]').forEach(button => button.addEventListener('click', openPalette));
}

// ---------------------------------------------------------------- keyboard

const isMac = /Mac|iPhone|iPad/.test(navigator.platform || '');

// Cmd/Ctrl+K works everywhere, including inside fields and the editor.
document.addEventListener('keydown', event => {
  if (!event.key || event.key.toLowerCase() !== 'k' || !(event.metaKey || event.ctrlKey) || event.altKey || event.shiftKey || !palette) return;
  // Ctrl+K is kill-line inside macOS text fields; leave it to the editor there.
  if (isMac && !event.metaKey && inTyping(event.target)) return;
  event.preventDefault();
  event.stopPropagation();
  if (palette.open) palette.close();
  else openPalette();
}, true);

document.addEventListener('keydown', event => {
  if (event.defaultPrevented || event.isComposing || !event.key) return;
  const key = event.key;
  if (keysDialog?.open && key === '?') { event.preventDefault(); keysDialog.close(); return; }
  if (anyDialogOpen()) return; // the palette handles its own keys on its input
  if (inTyping(event.target)) return;
  if (event.metaKey || event.ctrlKey || event.altKey) return;

  if (chordActive) {
    const href = chordTargets()[key];
    showChord(false);
    if (href) { event.preventDefault(); location.assign(href); }
    return;
  }

  const target = event.target;
  const control = onControl(target);
  const inWidget = Boolean(target.closest?.('[role="tablist"], [role="listbox"], [role="menu"], [role="radiogroup"], details[open]'));
  const row = selectedRow();

  switch (key) {
    case 'g': event.preventDefault(); showChord(true); return;
    case '?': event.preventDefault(); openKeys(); return;
    case '/': {
      const filter = $$('input[data-filter]').find(isVisible);
      if (filter) { event.preventDefault(); filter.focus(); filter.select(); }
      return;
    }
    case 'j': if (moveRow(1)) event.preventDefault(); return;
    case 'k': if (moveRow(-1)) event.preventDefault(); return;
    case 'ArrowDown': if (!inWidget && moveRow(1)) event.preventDefault(); return;
    case 'ArrowUp': if (!inWidget && moveRow(-1)) event.preventDefault(); return;
    case 'Enter': {
      if (control || !row) return;
      const href = rowHref(row);
      if (href) { event.preventDefault(); location.assign(href); }
      return;
    }
    case ' ': if (!control && row && toggleRow(row)) event.preventDefault(); return;
    case 'ArrowRight': if (!inWidget && !control && row && toggleRow(row, true)) event.preventDefault(); return;
    case 'ArrowLeft': if (!inWidget && !control && row && toggleRow(row, false)) event.preventDefault(); return;
    case 'Escape': {
      if (target.closest?.('details[open]')) return;
      if ($('#panel-Plan:not([hidden])')) { event.preventDefault(); $('#dismiss-plan').click(); return; }
      if (row && expandControl(row)?.getAttribute('aria-expanded') === 'true') { toggleRow(row, false); return; }
      const parent = $('main[data-parent-href]')?.dataset.parentHref;
      if (parent) location.assign(parent);
      return;
    }
  }

  if (/^[1-8]$/.test(key)) {
    const tabs = $$('[role="tab"]', $('[role="tablist"]') || document.createElement('div')).filter(tab => !tab.hidden);
    const tab = tabs[Number(key) - 1];
    if (tab) { event.preventDefault(); tab.click(); }
    return;
  }

  // A page may bind a single key to one of its own actions (data-key). Reserved keys above win.
  if (key.length === 1 && !event.shiftKey) {
    const action = pageActions().find(el => el.dataset.key === key);
    if (action) { event.preventDefault(); action.click(); }
  }
});

window.addEventListener('blur', () => showChord(false));

// The keyboard layer and the palette are bound. Tests, and anything else that must not
// press a key before it is listened for, wait for this instead of a delay.
document.documentElement.dataset.shellReady = 'true';
