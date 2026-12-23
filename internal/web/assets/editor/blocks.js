// The "Insert block" button of the file bar and its list.
export function bindBlockMenu(insert, root = document) {
  const button = root.querySelector('[data-blocks-button]');
  const menu = root.querySelector('[data-blocks-menu]');
  if (!button || !menu) return;
  const search = menu.querySelector('input[type="search"]');
  const items = () => [...menu.querySelectorAll('[data-slug], [data-blocks-link]')].filter(item => !item.hidden && !item.closest('[hidden]:not([data-blocks-menu])'));
  if (search) search.hidden = menu.querySelectorAll('[data-slug]').length <= 6;

  const filter = () => {
    const query = (search?.value || '').trim().toLowerCase();
    let shown = 0;
    for (const group of menu.querySelectorAll('[data-blocks-group]')) {
      let any = false;
      for (const item of group.querySelectorAll('[data-slug]')) {
        item.hidden = !!query && !`${item.textContent} ${group.dataset.blocksGroup}`.toLowerCase().includes(query);
        any ||= !item.hidden;
        shown += item.hidden ? 0 : 1;
      }
      group.hidden = !any;
    }
    const none = menu.querySelector('[data-blocks-none]');
    if (none) none.hidden = shown > 0;
  };
  const close = focus => {
    menu.hidden = true;
    button.setAttribute('aria-expanded', 'false');
    if (focus) button.focus();
  };
  const open = () => {
    if (search) search.value = '';
    filter();
    menu.hidden = false;
    button.setAttribute('aria-expanded', 'true');
    (search && !search.hidden ? search : items()[0])?.focus();
  };

  button.addEventListener('click', () => (menu.hidden ? open() : close()));
  search?.addEventListener('input', filter);
  menu.addEventListener('click', event => {
    const item = event.target.closest('[data-slug]');
    if (!item) return;
    close();
    insert(item.dataset.slug);
  });
  menu.addEventListener('keydown', event => {
    if (event.key === 'Escape') {
      event.preventDefault();
      close(true);
    } else if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault();
      const list = items(), at = list.indexOf(event.target), step = event.key === 'ArrowDown' ? 1 : -1;
      list[at < 0 ? (step > 0 ? 0 : list.length - 1) : (at + step + list.length) % list.length]?.focus();
    } else if (event.key === 'Enter' && event.target === search) {
      // Enter must not send the form the list sits in.
      event.preventDefault();
      items()[0]?.click();
    }
  });
  const outside = event => {
    const { target, type } = event;
    if (menu.hidden || menu.contains(target) || button.contains(target)) return;
    // Safari gives a clicked button no focus: it goes to what the list sits in,
    // which is not leaving the list.
    if (type === 'focusin' && target.contains(menu)) return;
    close();
  };
  root.addEventListener('pointerdown', outside);
  root.addEventListener('focusin', outside);
}
