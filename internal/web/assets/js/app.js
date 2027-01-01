// Keyboard layer and command palette for the app shell. One vanilla module, bundled by
// esbuild into static/vendor/app.js. Markup lives in templates/layout.html; this file adds
// behaviour only. Nothing here mutates server state: the palette navigates or clicks a
// control the page already exposes (data-palette-action).

import { reason } from './bar.js';
import './nav.js';
import './tip.js';
import { toggle } from './opens.js';
import './highlight.js';
import './entries.js';
import './save-changed.js';
import './routine-form.js';
import { rank, typed } from './rank.js';

const $ = (selector, root = document) => root.querySelector(selector);
const $$ = (selector, root = document) => Array.from(root.querySelectorAll(selector));
const isVisible = el => !el.hidden && !el.closest('[hidden]') && el.getClientRects().length > 0;

const palette = $('#palette');
const input = $('#palette-input');
const list = $('#palette-list');
const status = $('#palette-status');
const note = $('#palette-note');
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
  if (row?.matches('.ui-opens')) return row;
  if (!row?.hasAttribute('data-expand-target')) return row && $('.ui-opens-row', row);
  return row.hasAttribute('aria-expanded') ? row : $('[aria-expanded]', row);
}

function toggleRow(row, force) {
  const control = expandControl(row);
  if (!control) return false;
  const next = force ?? control.getAttribute('aria-expanded') !== 'true';
  if (control.getAttribute('aria-expanded') === String(next)) return true;
  if (control.matches('.ui-opens')) { control.click(); return true; }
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
// at the top of the page. The control that answers to the same name takes it, the
// one that opens the same part (its text may tell the time), or the region that
// was swapped.
const held = new WeakMap();
const nameOf = el => el.getAttribute('aria-label') || el.getAttribute('name') || el.textContent.trim();
function hold({ detail: { elt, target, xhr } }) {
  if (held.get(xhr) === null) return;
  const active = document.activeElement;
  // The list of containers is not read again while it holds the focus, and gives it back itself.
  if (elt.matches('[data-stack-container-action]')) held.set(xhr, null);
  else if (active && active !== document.body && (elt.contains(active) || target?.contains(active))) held.set(xhr, active);
}
document.addEventListener('htmx:beforeRequest', hold);
// The focus may have moved there while the answer was on its way.
document.addEventListener('htmx:beforeSwap', hold);
document.addEventListener('htmx:afterSettle', event => {
  const { target, xhr } = event.detail;
  const was = held.get(xhr);
  if (!was || !target?.isConnected) return;
  held.delete(xhr);
  // After whatever else moves the focus on this swap.
  setTimeout(() => {
    if (document.activeElement && document.activeElement !== document.body) return;
    const opens = was.getAttribute('aria-controls'), usable = $$(was.tagName, target).filter(el => !el.disabled);
    const again = was.isConnected ? was : opens && usable.find(el => el.getAttribute('aria-controls') === opens) || usable.find(el => nameOf(el) === nameOf(was));
    if (!again && !target.hasAttribute('tabindex')) target.tabIndex = -1;
    (again || target).focus({ preventScroll: true });
  });
});

// Static lists (Snippets, Networks & volumes): <input data-filter data-filter-rows="#container"
// data-filter-empty="#message"> hides the container's [data-row] rows that do not contain the text.
// A ticked row stays, so what was chosen is always in sight.
for (const input of $$('input[data-filter][data-filter-rows]')) {
  const scope = $(input.dataset.filterRows);
  const empty = input.dataset.filterEmpty && $(input.dataset.filterEmpty);
  if (!scope) continue;
  input.addEventListener('input', () => {
    const query = input.value.trim().toLowerCase();
    let found = 0;
    for (const row of $$('[data-row]', scope)) {
      const match = row.textContent.toLowerCase().includes(query);
      row.hidden = !match && !$('input:checked', row);
      if (match) found += 1;
    }
    if (empty) empty.hidden = found > 0 || !query;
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
const chordTargets = () => ({ d: navHref('/'), s: navHref('/stacks'), c: navHref('/containers'), i: navHref('/resources'), h: hostsHref() || undefined,y: $('a[href="/activity"]') ? '/activity' : undefined, ',': '/settings' });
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

const RESULT_CAP = 50;
const RECENT_CAP = 5;

let data = null; // last /web/palette payload for this open
let paletteState = 'idle'; // loading | ready | failed | expired
let openSeq = 0;
let items = [];
let selected = 0;

const capital = word => word[0].toUpperCase() + word.slice(1);
const stackOf = path => {
  const found = /^\/stacks\/[^/]+\/([^/]+)$/.exec(path); // /stacks/<host>/<name>
  return found ? decodeURIComponent(found[1]) : '';
};

// ---- what was opened last, in this browser

const RECENT = 'brine-recent';
function recent() {
  try { return JSON.parse(localStorage.getItem(RECENT)) || []; }
  catch { return []; }
}
function remember(href) {
  try { localStorage.setItem(RECENT, JSON.stringify([href, ...recent().filter(other => other !== href)].slice(0, 2 * RECENT_CAP))); }
  catch { /* storage is off: nothing is recent */ }
}
if (stackOf(location.pathname) || /\/containers\/[^/]+$/.test(location.pathname)) remember(location.pathname);

// ---- running an action

// An action is a press of its own button, so it has that button's checks, dialogs and
// refusals. The palette sends nothing by a way of its own.
const BUTTONS = {
  plan: '#host-plan-button', update: '#host-update-button', restart: '#host-restart-button', stop: '#host-stop-button',
  start: '#host-start-button', down: '#host-down-button', logs: '#tab-Logs', pair: '[data-host-open]',
  teardown: '#host-teardown-button', delete: '#stack-delete-button',
};
// These are never pressed from here: the stack's page is opened, with the button focused
// where it has one. Emergency stop is a container's own button.
const SHOWN_ONLY = ['teardown', 'delete', 'emergency stop'];

function press(verb) {
  const button = $(BUTTONS[verb]);
  if (!button) { window.showToast?.(`${capital(verb)} is not offered here`, 'error'); return; }
  if (SHOWN_ONLY.includes(verb)) {
    if (button.closest('.ui-sheet')) $('[data-sheet="actions-sheet"]')?.click();
    button.focus();
    return;
  }
  const why = reason(button);
  if (why) window.showToast?.(why, 'error');
  else button.click();
}

// The press waits for the page it is for. Only this origin can leave one, so no link
// from elsewhere presses anything.
const PRESS = 'brine-palette-press';
function pressOn(path, verb) {
  if (path === location.pathname) { press(verb); return; }
  sessionStorage.setItem(PRESS, JSON.stringify({ path, verb, at: Date.now() }));
  location.assign(path);
}
document.addEventListener('click', event => {
  const link = event.target.closest?.('a[data-press]');
  if (!link || event.button || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
  event.preventDefault();
  pressOn(link.pathname, link.dataset.press);
});
// After load, when htmx and the page's own scripts listen to the button.
window.addEventListener('load', () => {
  let left;
  try {
    left = JSON.parse(sessionStorage.getItem(PRESS));
    sessionStorage.removeItem(PRESS);
  } catch { return; }
  if (left?.path === location.pathname && Date.now() - left.at < 30000) press(left.verb);
});

// ---- what is listed

function fallbackPages() {
  return $$('.ui-shell-nav a, .ui-shell-more a').map(a => ({ label: a.textContent.trim(), href: a.getAttribute('href'), group: 'page' }));
}

const visit = href => () => { remember(href); location.assign(navHref(href)); };

function things() {
  const current = stackOf(location.pathname);
  const actions = pageActions().map(el => ({
    name: el.dataset.paletteAction, kind: 'action', hint: current || 'action', stack: current,
    keys: el.dataset.key ? [el.dataset.key] : [], run: () => el.click(),
  }));
  const covered = new Set(actions.map(action => action.name));
  const stacks = (data?.stacks || []).map(stack => ({ name: stack.name, kind: 'stack', stack: stack.name, also: stack.also, href: stack.href, run: visit(stack.href) }));
  const containers = (data?.containers || []).map(c => ({
    name: c.name, kind: 'container', hint: c.host ? `container · ${c.host}` : 'container', stack: c.stack, also: `${c.stack} ${c.host || ''}`, href: c.href, run: visit(c.href),
  }));
  const pages = (data?.pages || fallbackPages()).filter(page => !covered.has(page.label)).map(page => ({
    name: page.label, kind: page.group, also: page.also, keys: page.keys, href: page.href, run: visit(page.href),
  }));
  const commands = [];
  const command = (name, also, run, keys) => commands.push({ name, kind: 'action', also, run, keys });
  if (data?.actions?.includes('pair') && !covered.has('Add host')) command('Add host', 'pair host', () => pressOn('/hosts', 'pair'));
  command('Switch theme', 'dark light mode color', () => window.setBrineTheme(document.documentElement.dataset.theme === 'dark' ? 'light' : 'dark'));
  const signOut = $('form[action="/logout"]');
  if (signOut) command('Sign out', 'log out logout', () => signOut.requestSubmit());
  // No key hints at phone width or on touch.
  if (!matchMedia('(max-width: 680px), (hover: none)').matches) command('Keyboard shortcuts', 'help keys', openKeys, ['?']);
  return { current, actions, stacks, containers, pages, commands };
}

// "restart media": one entry for each stack that matches, pressed on that stack's page.
function typedActions(query, { current, actions, stacks }) {
  const meant = typed(query, data?.actions?.filter(verb => verb !== 'pair') || []);
  if (!meant) return { rest: false, list: [] };
  const offered = new Set(actions.map(action => action.name.toLowerCase()));
  // By name only: "stop sonarr" must not offer to stop the whole stack a service is in.
  const list = rank(stacks.map(stack => ({ ...stack, also: '' })), meant.stack, current).flatMap(stack => meant.verbs
    // On the page one is on, what has no button there is not offered, nor listed twice.
    .filter(verb => stack.href !== location.pathname || ($(BUTTONS[verb]) && (meant.stack || !offered.has(verb))))
    .map(verb => ({
      name: `${capital(verb)} ${stack.name}`, kind: 'action',
      hint: SHOWN_ONLY.includes(verb) ? 'opens the stack' : 'action',
      run: BUTTONS[verb] ? () => pressOn(stack.href, verb) : visit(stack.href),
    })));
  return { rest: Boolean(meant.stack), list };
}

function buildItems(query) {
  const all = things();
  const listed = [...all.actions, ...all.stacks, ...all.containers, ...all.pages, ...all.commands];
  if (!query.trim()) {
    const byHref = new Map([...all.stacks, ...all.containers].map(thing => [thing.href, thing]));
    let last = recent().filter(href => href !== location.pathname).map(href => byHref.get(href)).filter(Boolean);
    if (!last.length) last = all.stacks.filter(stack => stack.href !== location.pathname);
    return [...last.slice(0, RECENT_CAP), ...all.actions, ...all.pages.filter(page => page.keys?.length)];
  }
  const found = rank(listed, query, all.current);
  const { rest, list } = typedActions(query, all);
  // With a stack typed after it, the action is what was asked for.
  return (rest ? [...list, ...found] : [...found, ...list]).slice(0, RESULT_CAP);
}

function span(text, className) {
  const el = document.createElement('span');
  el.textContent = text;
  if (className) el.className = className;
  return el;
}

function notes() {
  const out = [];
  if (paletteState === 'loading') out.push('Loading…');
  if (paletteState === 'failed') out.push('Stacks and containers not loaded');
  if (paletteState === 'expired') out.push('Signed out. Reload the page.');
  for (const name of data?.unavailable || []) out.push(`${capital(name)} unavailable`);
  return out;
}

function renderPalette() {
  items = buildItems(input.value);
  selected = Math.min(selected, Math.max(0, items.length - 1));
  list.replaceChildren(...items.map((item, index) => {
    const li = document.createElement('li');
    li.className = 'ui-palette-item';
    li.id = `palette-option-${index}`;
    li.setAttribute('role', 'option');
    li.setAttribute('aria-selected', String(index === selected));
    li.dataset.index = String(index);
    li.append(span(item.name, 'ui-palette-name'), ' ', span(item.hint || item.kind, 'ui-palette-sub'));
    if (item.keys?.length) {
      const right = span('', 'ui-palette-right');
      right.append(...item.keys.map(key => Object.assign(document.createElement('kbd'), { className: 'ui-kbd', textContent: key })));
      li.append(right);
    }
    return li;
  }));
  if (items.length) input.setAttribute('aria-activedescendant', `palette-option-${selected}`);
  else input.removeAttribute('aria-activedescendant');
  input.setAttribute('aria-expanded', String(Boolean(items.length)));
  $('[aria-selected="true"]', list)?.scrollIntoView({ block: 'nearest' });
  const said = notes();
  if (!items.length && paletteState === 'ready') said.unshift('No matches');
  note.replaceChildren(...said.map(text => span(text)));
  status.textContent = [items.length ? `${items.length} results` : 'No results', ...said].join('. ');
}

// Arrows move the mark alone; the rows stay.
function movePalette(step) {
  if (!items.length) return;
  selected = Math.min(items.length - 1, Math.max(0, selected + step));
  [...list.children].forEach((li, index) => li.setAttribute('aria-selected', String(index === selected)));
  input.setAttribute('aria-activedescendant', `palette-option-${selected}`);
  list.children[selected].scrollIntoView({ block: 'nearest' });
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
  // One read for each opening; typing asks nothing.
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
  setTimeout(item.run, 0);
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
if (!isMac) for (const key of $$('.ui-kbd')) key.textContent = key.textContent.replace('⌘', key.textContent === '⌘' ? 'Ctrl' : 'Ctrl ');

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
      if (!row.dataset.href && $('.ui-opens-row', row)) { event.preventDefault(); toggleRow(row); return; } // the line opens in place
      const href = rowHref(row);
      if (href) { event.preventDefault(); location.assign(href); }
      return;
    }
    case ' ': if (!control && row && toggleRow(row)) event.preventDefault(); return;
    case 'ArrowRight': if (!inWidget && !control && row && toggleRow(row, true)) event.preventDefault(); return;
    case 'ArrowLeft': if (!inWidget && !control && row && toggleRow(row, false)) event.preventDefault(); return;
    case 'Escape': {
      if (target.closest?.('details[open]')) return;
      if ($('#panel-Plan:not([hidden])')) { event.preventDefault(); document.dispatchEvent(new Event('brine:close-plan')); return; }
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
    // A key that opens a menu leaves the focus on its button, for the arrow keys.
    if (action?.closest('.ui-menu')) action.focus();
    if (action) { event.preventDefault(); action.click(); }
  }
});

window.addEventListener('blur', () => showChord(false));

// The keyboard layer and the palette are bound. Tests, and anything else that must not
// press a key before it is listened for, wait for this instead of a delay.
document.documentElement.dataset.shellReady = 'true';
