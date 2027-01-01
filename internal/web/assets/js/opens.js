// What opens in place (ui/opens): a button names the element it opens. What a person opened or closed stays so when
// live updates draw either of them again, by the element's ID.

const OPENS = '.ui-opens, [data-opens]'; // the second for a button that shows another sign
const chosen = new Map();
const openerOf = id => [...document.querySelectorAll(OPENS)].find(button => button.getAttribute('aria-controls') === id);

function show(button, open) {
  button.setAttribute('aria-expanded', String(open));
  const part = document.getElementById(button.getAttribute('aria-controls'));
  if (part) part.hidden = !open;
}

export function toggle(button, open = button.getAttribute('aria-expanded') !== 'true') {
  chosen.set(button.getAttribute('aria-controls'), open);
  show(button, open);
  // Of the buttons with the same data-opens-one, one is open at a time.
  const one = open && button.dataset.opensOne;
  if (!one) return;
  for (const other of document.querySelectorAll(`[data-opens-one="${CSS.escape(one)}"][aria-expanded="true"]`)) if (other !== button) toggle(other, false);
}

// Opens every closed part that an element is in.
export function reveal(element) {
  for (let at = element.closest('[hidden][id]'); at; at = at.parentElement.closest('[hidden][id]')) {
    const button = openerOf(at.id);
    if (!button) return;
    toggle(button, true);
  }
}

document.addEventListener('click', event => {
  const button = event.target.closest?.(OPENS);
  if (button) toggle(button);
  // A menu closes when a link in it opens elsewhere, or anything outside it is pressed.
  const chosenLink = event.target.closest?.('.ui-menu-pop a[target="_blank"]');
  if (chosenLink) {
    const opener = openerOf(chosenLink.closest('.ui-menu-pop').id);
    if (opener) { toggle(opener, false); opener.focus(); }
  }
  for (const menu of document.querySelectorAll('.ui-menu-pop[id]:not([hidden])')) {
    const opener = openerOf(menu.id);
    if (opener && opener !== button && !menu.contains(event.target)) toggle(opener, false);
  }
});

// The arrow keys move through the links of a menu with data-arrows, also from the button that opened it.
document.addEventListener('keydown', event => {
  if (!['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(event.key) || event.defaultPrevented || event.altKey || event.ctrlKey || event.metaKey) return;
  const menu = event.target.closest?.('.ui-menu')?.querySelector('.ui-menu-pop[data-arrows]:not([hidden])');
  if (!menu) return;
  const items = [...menu.querySelectorAll('.ui-menu-item')];
  const at = items.indexOf(event.target);
  const next = { ArrowDown: at + 1, ArrowUp: at < 0 ? -1 : at - 1, Home: 0, End: -1 }[event.key];
  event.preventDefault();
  items.at(next % items.length).focus();
});

// Where the browser refuses an entry, the entry's help opens by itself.
document.addEventListener('invalid', event => {
  const button = event.target.id && openerOf(event.target.id + '-help');
  if (button) toggle(button, true);
}, true);

// What is open is drawn closed until the observer below has run, and htmx lays the page out in between to give back the
// focus. The drawn element keeps its height meanwhile, so that the page does not scroll.
document.addEventListener('htmx:beforeSwap', ({ detail: { target } }) => {
  if (!target.querySelector('[aria-expanded="true"]')) return;
  target.style.minHeight = `${target.getBoundingClientRect().height}px`; // not offsetHeight, which is rounded
  setTimeout(() => { target.style.minHeight = ''; });
});

// Escape closes the innermost open part around the focus, and gives its button the focus.
document.addEventListener('keydown', event => {
  if (event.key !== 'Escape' || event.defaultPrevented || event.target.closest?.('input:not([type="checkbox"]), textarea, select, .cm-editor')) return;
  for (let at = event.target; at instanceof Element; at = at.parentElement) {
    const button = at.matches(OPENS) ? at : at.id && openerOf(at.id);
    if (!button || button.getAttribute('aria-expanded') !== 'true') continue;
    event.preventDefault();
    toggle(button, false);
    button.focus();
    return;
  }
});

// Runs before the new content is painted, whoever put it there.
new MutationObserver(changes => {
  if (!chosen.size || !changes.some(change => change.addedNodes.length)) return;
  for (const [id, open] of chosen) {
    const button = openerOf(id);
    if (button) show(button, open);
  }
}).observe(document.body, { childList: true, subtree: true });
