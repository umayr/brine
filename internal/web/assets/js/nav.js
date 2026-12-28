// The pages in the header: as many as the line has room for, the rest behind More.
import { toggle } from './opens.js';

const nav = document.querySelector('.ui-shell-nav');
if (nav) {
  const more = document.querySelector('.ui-shell-more');
  const opener = more.querySelector('button');
  const menu = document.getElementById('shell-more');
  const pages = [...nav.querySelectorAll('a')];
  let shown = '';

  const place = fit => {
    pages.forEach((page, i) => page.classList.toggle('ui-menu-item', i >= fit));
    nav.append(...pages.slice(0, fit));
    menu.append(...pages.slice(fit));
  };
  // Those on the first line; the stylesheet wraps and cuts off the others.
  const fitting = () => pages.filter(page => nav.contains(page) && page.offsetTop === pages[0].offsetTop).length;

  function arrange() {
    if (!nav.getClientRects().length) return; // a phone has its bar
    const focused = document.activeElement;
    place(pages.length);
    more.hidden = true;
    if (fitting() < pages.length) {
      more.hidden = false; // it takes room itself
      place(Math.max(1, fitting()));
    }
    const now = String(menu.childElementCount);
    if (now !== shown && !menu.hidden) toggle(opener, false);
    shown = now;
    if (pages.includes(focused)) (nav.contains(focused) || !menu.hidden ? focused : opener).focus({ preventScroll: true });
  }

  new ResizeObserver(arrange).observe(nav.parentElement);
  document.fonts?.ready.then(arrange);
}
