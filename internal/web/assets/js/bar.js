// The phone's bar and sheets. A page's own action group (.ui-bar-actions) is one set of buttons for every width: on a
// phone those not on the bar are moved into the sheet behind More, and moved back when the page is wide again. They
// keep their listeners, HTMX bindings, confirmations and the rules for when they are off.

const PHONE = matchMedia('(max-width: 680px)');

// ---------------------------------------------------------------- sheets

document.addEventListener('click', event => {
  const opener = event.target.closest('[data-sheet]');
  if (opener) { open(document.getElementById(opener.dataset.sheet)); return; }
  // A click on the dialog itself is a click on what is around the sheet.
  if (event.target.matches('dialog.ui-sheet') || event.target.closest('[data-sheet-close]')) event.target.closest('dialog').close();
  else if (event.target.closest('[data-theme-toggle]')) window.setBrineTheme(document.documentElement.dataset.theme === 'dark' ? 'light' : 'dark');
});

function open(sheet) {
  if (!sheet || sheet.open) return;
  explain(sheet);
  sheet.showModal();
}

PHONE.addEventListener('change', () => {
  if (!PHONE.matches) document.querySelectorAll('dialog.ui-sheet[open]').forEach(sheet => sheet.close());
});

// ---------------------------------------------------------------- a page's actions

// Why an action is off, in the words the page already has for it.
export function reason(button) {
  if (button.dataset.idle) return button.dataset.idle;
  if (!button.disabled && button.getAttribute('aria-disabled') !== 'true') return '';
  const described = (button.getAttribute('aria-describedby') || '').split(' ')
    .map(id => document.getElementById(id)?.textContent.trim()).filter(Boolean).join(' ');
  return described || button.dataset.tip || button.title || 'Not available now.';
}

// Each row of the sheet says what its action does, or why it cannot.
function explain(sheet) {
  for (const button of sheet.querySelectorAll('[data-sheet-actions] button')) {
    const line = button.querySelector('.ui-action-does');
    if (!line) continue;
    line.dataset.does ??= line.textContent;
    const why = reason(button);
    line.textContent = why ? `Off: ${why}` : line.dataset.does;
    line.toggleAttribute('aria-hidden', !why);
  }
}

const group = document.querySelector('[data-bar-actions]');
const sheet = document.getElementById('actions-sheet');
if (group && sheet) {
  const list = sheet.querySelector('[data-sheet-actions]');
  const more = group.querySelector('.ui-bar-more');
  const buttons = [...group.querySelectorAll('button:not(.ui-bar-more)')];
  // Where each button stands on a wide page.
  const places = new Map(buttons.map(button => {
    const place = document.createComment('');
    button.before(place);
    return [button, place];
  }));
  const rule = document.createElement('hr');
  let shown = '';

  // Start takes Stop's place when the page shows that nothing runs.
  function onBar() {
    const { total, up } = document.querySelector('#stack-state [data-observed]')?.dataset || {};
    const start = group.querySelector('#host-start-button') || list.querySelector('#host-start-button');
    const stopped = start && Number(total) > 0 && up === '0';
    return buttons.filter(button => button.id === 'host-start-button' ? stopped
      : button.id === 'host-stop-button' ? !stopped : button.hasAttribute('data-bar'));
  }

  function arrange() {
    const bar = PHONE.matches ? onBar() : buttons;
    const next = `${PHONE.matches} ${bar.map(button => button.id).join()}`;
    if (next === shown) return;
    shown = next;
    const focused = buttons.find(button => button === document.activeElement);
    for (const [button, place] of places) place.after(button);
    rule.remove();
    list.replaceChildren(...buttons.filter(button => !bar.includes(button)));
    const danger = list.querySelector('[data-bar-danger]');
    if (danger) list.insertBefore(rule, danger);
    more.hidden = !list.childElementCount;
    // The bar keeps the order of the wide page, so the keyboard does too.
    if (focused && bar.includes(focused)) focused.focus({ preventScroll: true });
    if (sheet.open) explain(sheet);
  }

  // The sheet closes before the action runs: what it opens or focuses is on the page.
  list.addEventListener('click', event => {
    const button = event.target.closest('button');
    if (!button || reason(button)) return;
    sheet.close();
    if (button.id === 'host-job-button') requestAnimationFrame(() => document.getElementById('host-job-form')?.scrollIntoView({ block: 'nearest' }));
  }, true);

  PHONE.addEventListener('change', arrange);
  // The state is replaced by inventory reads and by whole-statusline reads.
  const head = document.getElementById('stack-head-name');
  if (head) new MutationObserver(arrange).observe(head.parentElement, { childList: true, subtree: true });
  arrange();
}

// ---------------------------------------------------------------- the on-screen keyboard

// A fixed bar is behind the keyboard where the keyboard does not resize the page, so it is lifted by what the keyboard
// covers, and the field being typed in is brought above it.
const view = window.visualViewport;
if (view) {
  const lift = () => {
    // Zooming in also shrinks what is seen; that is no keyboard.
    const covered = view.scale < 1.01 ? Math.round(innerHeight - view.height - view.offsetTop) : 0;
    const keyboard = PHONE.matches && covered > 80 ? covered : 0;
    const before = document.documentElement.style.getPropertyValue('--keyboard');
    document.documentElement.style.setProperty('--keyboard', `${keyboard}px`);
    const field = document.activeElement;
    if (keyboard && before !== `${keyboard}px` && field?.matches('input, textarea')) field.scrollIntoView({ block: 'center' });
  };
  view.addEventListener('resize', lift);
  view.addEventListener('scroll', lift);
}
