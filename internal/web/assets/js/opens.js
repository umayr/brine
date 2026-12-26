// What opens in place (ui/opens): a button names the element it opens. What a person opened or closed stays so when
// live updates draw either of them again, by the element's ID.

const chosen = new Map();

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
    const button = document.querySelector(`.ui-opens[aria-controls="${CSS.escape(at.id)}"]`);
    if (!button) return;
    toggle(button, true);
  }
}

document.addEventListener('click', event => {
  const button = event.target.closest?.('.ui-opens');
  if (button) toggle(button);
});

// Where the browser refuses an entry, the entry's help opens by itself.
document.addEventListener('invalid', event => {
  const button = event.target.id && document.querySelector(`.ui-opens[aria-controls="${CSS.escape(event.target.id)}-help"]`);
  if (button) toggle(button, true);
}, true);

// Escape closes the innermost open part around the focus, and gives its button the focus.
document.addEventListener('keydown', event => {
  if (event.key !== 'Escape' || event.defaultPrevented || event.target.closest?.('input, textarea, select, .cm-editor')) return;
  for (let at = event.target; at instanceof Element; at = at.parentElement) {
    const button = at.matches('.ui-opens') ? at : at.id && document.querySelector(`.ui-opens[aria-controls="${CSS.escape(at.id)}"]`);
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
    const button = document.querySelector(`.ui-opens[aria-controls="${CSS.escape(id)}"]`);
    if (button) show(button, open);
  }
}).observe(document.body, { childList: true, subtree: true });
