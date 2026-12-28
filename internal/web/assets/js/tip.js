// The one tooltip, for every element with data-tip. Hover shows it after 350 ms, keyboard focus at once, and on a touch
// screen a tap on a mark, pips, meter or port shows it (a tap elsewhere in the row still opens the row). Escape closes it and
// does nothing else; scrolling and leaving close it. While shown, its target is described by it. Keyboard focus is focus
// that Tab or an arrow moved: a button that gets the focus back after a press says nothing. A touch screen is told no keys.
const box = document.createElement('div');
box.id = 'ui-tipbox';
box.className = 'ui-tip';
box.setAttribute('role', 'tooltip');
box.hidden = true;

const SYMBOLS = '.ui-mark, .ui-pips, .ui-meter, [data-stack-port]';
const DELAY = 350;
let shown = null;
let timer = 0;
let described = null;
let moved = false;
let pressed = '';

const targetOf = node => node?.closest?.('[data-tip]') || null;
const touch = matchMedia('(hover: none)');

function hide() {
  clearTimeout(timer);
  if (shown) {
    if (described === null) shown.removeAttribute('aria-describedby');
    else shown.setAttribute('aria-describedby', described);
  }
  shown = null;
  box.hidden = true;
}

function show(target) {
  hide();
  if (!target.isConnected || !target.dataset.tip) return;
  shown = target;
  // A key is named last, as in "Logs (l)".
  box.textContent = touch.matches ? target.dataset.tip.replace(/ \([a-z0-9?]\)$/i, '') : target.dataset.tip;
  // A modal dialog is above the page, so its tooltip has to be inside it.
  (target.closest('dialog[open]') || document.body).append(box);
  box.hidden = false;
  described = target.getAttribute('aria-describedby');
  target.setAttribute('aria-describedby', described ? `${described} ${box.id}` : box.id);
  const at = target.getBoundingClientRect(), size = box.getBoundingClientRect(), gap = 6;
  // A phone's bar is not room to show anything in.
  const floor = Math.min(innerHeight, ...[...document.querySelectorAll('.ui-bar')].filter(bar => getComputedStyle(bar).position === 'fixed' && bar.getClientRects().length).map(bar => bar.getBoundingClientRect().top));
  const below = at.bottom + gap + size.height <= floor;
  box.style.top = `${Math.max(0, below ? at.bottom + gap : at.top - gap - size.height)}px`;
  box.style.left = `${Math.max(8, Math.min(at.left, innerWidth - size.width - 8))}px`;
}

document.addEventListener('pointerover', event => {
  // A button that comes back under a pointer that stayed where it pressed is not hovered anew.
  if (event.pointerType === 'touch' || `${event.clientX},${event.clientY}` === pressed) return;
  const target = targetOf(event.target);
  if (target === shown && shown) return;
  hide();
  if (target) timer = setTimeout(() => show(target), DELAY);
});
document.addEventListener('focusin', event => {
  const target = targetOf(event.target);
  if (target && moved && event.target.matches(':focus-visible')) show(target);
});
document.addEventListener('focusout', hide);
// Shift and the like are on the way to a key, not one of their own.
document.addEventListener('keydown', event => {
  if (!['Shift', 'Control', 'Alt', 'Meta'].includes(event.key)) moved = event.key === 'Tab' || event.key.startsWith('Arrow') || event.key === 'Home' || event.key === 'End';
}, true);
document.addEventListener('pointerdown', event => {
  moved = false;
  pressed = `${event.clientX},${event.clientY}`;
}, true);
document.addEventListener('click', event => {
  const symbol = event.target.closest?.(SYMBOLS);
  if (touch.matches && symbol && targetOf(symbol) === symbol) {
    event.preventDefault();
    event.stopPropagation();
    show(symbol);
  } else hide();
}, true);
document.addEventListener('keydown', event => {
  if (event.key !== 'Escape' || box.hidden) return;
  event.preventDefault();
  event.stopImmediatePropagation();
  hide();
}, true);
addEventListener('scroll', hide, true);
addEventListener('resize', hide);
document.addEventListener('htmx:beforeSwap', hide);
