// The lines of a person's access: added, removed, and what they reach together.
(() => {
  const form = document.querySelector('[data-access]');
  if (!form) return;
  const lines = form.querySelector('[data-access-lines]');
  const blank = form.querySelector('[data-access-line]');
  const add = form.querySelector('[data-access-add]');
  const target = line => line.querySelector('[name="target"]');
  const reached = option => JSON.parse(option.dataset.reaches || '[]') || [];

  function tell() {
    // What Edit reaches is said below the line that gives it.
    for (const line of lines.querySelectorAll('[data-line]')) {
      const warns = line.querySelector('[data-access-warns]');
      const words = target(line).selectedOptions[0].dataset.warns;
      // Said again only when it changes, so that it is read out once.
      if (warns.textContent !== words) warns.textContent = words;
      warns.hidden = line.querySelector('[name="level"]').value !== 'edit';
    }
    const chosen = [...lines.querySelectorAll('[name="target"]')].map(select => select.selectedOptions[0]);
    const names = [...new Set(chosen.flatMap(reached))].sort();
    form.querySelector('[data-access-none]').hidden = chosen.length > 0;
    form.querySelector('[data-access-reaches]').textContent = chosen.some(option => option.value === 'all')
      ? 'Reaches every stack, later ones too'
      : names.length ? `Reaches ${names.join(', ')}` : '';
  }

  add.addEventListener('click', () => {
    lines.append(blank.content.cloneNode(true));
    const select = target(lines.lastElementChild);
    // The first stack that no line is for yet.
    const taken = new Set([...lines.children].slice(0, -1).map(line => target(line).value));
    const free = [...select.options].find(option => option.value.startsWith('stack:') && !taken.has(option.value));
    if (free) select.value = free.value;
    select.focus();
    tell();
  });
  lines.addEventListener('click', event => {
    const line = event.target.closest('[data-access-remove]')?.closest('[data-line]');
    if (!line) return;
    const next = line.nextElementSibling || line.previousElementSibling;
    line.remove();
    (next?.querySelector('[data-access-remove]') || add).focus();
    tell();
  });
  lines.addEventListener('change', tell);
  tell();
})();
