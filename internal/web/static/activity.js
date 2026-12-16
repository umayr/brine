// Activity list: "/" focuses the filter (handled by the shell) and typing narrows the
// rows already on the page at once. Enter submits the form, which filters every page.
(function () {
  const view = document.querySelector('[data-activity-view]');
  if (!view) return;
  const search = view.querySelector('[data-activity-search]');
  const rows = Array.from(view.querySelectorAll('[data-activity-row]'));
  if (!search || !rows.length) return;
  search.addEventListener('input', () => {
    const terms = search.value.toLowerCase().split(/\s+/).filter(Boolean);
    for (const row of rows) {
      const text = Array.from(row.cells).map(cell => cell.textContent).join(' ').toLowerCase();
      row.hidden = !terms.every(term => text.includes(term));
    }
  });
  for (const select of view.querySelectorAll('[data-activity-select]')) {
    select.addEventListener('change', () => select.form.requestSubmit());
  }
})();
