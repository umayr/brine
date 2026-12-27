// The CPU and memory of each stack on a wide Dashboard: one read for them all, asked only while the window is wide, the
// page is seen and no dialog is open, and again as Live updates says, but no more than every 15 seconds. The list is
// swapped by HTMX, so what was read lives here and is put back after every swap. Nothing here changes server state.
(() => {
  const inventory = document.getElementById('stack-inventory');
  if (!inventory) return;
  const wide = matchMedia('(min-width: 1441px)');
  const EVERY = 15000;
  let figures = new Map(); // "host/stack" to what was read
  let readAt = 0, reading = false, old = false;

  function apply() {
    for (const place of inventory.querySelectorAll('[data-use-of]')) {
      const found = figures.get(place.dataset.useOf);
      const kind = place.dataset.use;
      // Nothing running has no figure; one that runs and was not measured is not available, never zero.
      const text = found?.running ? found[kind] || '—' : '';
      const label = kind === 'cpu' ? 'CPU' : 'Memory';
      const said = !text ? '' : text === '—' ? `${label} not available` : `${label} ${text}${old ? ', last read' : ''}`;
      if (place.dataset.said === said) continue;
      place.dataset.said = said;
      place.classList.toggle('ui-use-old', old && Boolean(text));
      const shown = document.createElement('span');
      shown.setAttribute('aria-hidden', 'true');
      shown.textContent = text;
      const sentence = document.createElement('span');
      sentence.className = 'sr-only';
      sentence.textContent = said;
      if (said) { place.dataset.tip = said; place.replaceChildren(shown, sentence); }
      else { delete place.dataset.tip; place.replaceChildren(); }
    }
  }

  async function read() {
    reading = true;
    readAt = Date.now();
    try {
      const response = await fetch('/web/usage' + location.search, { credentials: 'same-origin', cache: 'no-store', signal: AbortSignal.timeout(20000) });
      if (!response.ok || response.redirected) throw new Error(String(response.status));
      const body = await response.json();
      figures = new Map(body.stacks.map(f => [`${f.host}/${f.stack}`, f]));
      old = false;
    } catch (_) {
      old = true; // the last figures stay, shown as old
    }
    reading = false;
    apply();
  }

  function due() {
    if (reading || !wide.matches || document.hidden || document.querySelector('dialog[open]')) return false;
    if (!inventory.querySelector('[data-use-of]')) return false;
    if (!readAt) return true;
    const { enabled, interval } = BrineUI.live.read();
    return enabled && Date.now() - readAt >= Math.max(interval * 1000, EVERY) - 500;
  }
  const check = () => { if (due()) read(); };

  inventory.addEventListener('htmx:afterSwap', () => { apply(); check(); });
  document.addEventListener('click', event => { if (event.target.closest('[data-refresh], [data-hosts-refresh]')) { readAt = 0; check(); } });
  setInterval(check, 1000);
})();
