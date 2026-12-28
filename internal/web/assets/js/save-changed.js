// In a part with data-save-changed, a form's Save shows once something in it differs from what is saved. Without this
// script it is there from the start. A section with something wrong or unknown in it keeps it, so it can be saved again.

const root = document.querySelector('[data-save-changed]');
const saveOf = form => form.querySelector('.ui-save button[type="submit"]');
const fieldsOf = form => [...form.elements].filter(el => el.matches('input:not([type="hidden"]), select, textarea'));
const isChoice = el => el.type === 'checkbox' || el.type === 'radio';
const last = new WeakMap(); // the field of a form that a person changed last
const sent = new WeakMap(); // what a form's request holds, and whether Save had the focus

function changed(el) {
  if (isChoice(el)) return el.checked !== el.defaultChecked;
  if (el.tagName !== 'SELECT') return el.value !== el.defaultValue;
  const saved = [...el.options].findIndex(option => option.defaultSelected);
  return el.selectedIndex !== Math.max(saved, 0);
}

function update(form) {
  const save = saveOf(form);
  if (!save) return;
  const wrong = (form.closest('section') ?? form).querySelector('.ui-alert-wrong:not([hidden]), .ui-alert-unknown:not([hidden])');
  save.hidden = !wrong && !fieldsOf(form).some(changed);
}

function keep([el, value]) {
  if (isChoice(el)) el.defaultChecked = value;
  else if (el.tagName !== 'SELECT') el.defaultValue = value;
  else for (const option of el.options) option.defaultSelected = option.index === value;
}

if (root) {
  const updateAll = () => root.querySelectorAll('form').forEach(update);
  for (const type of ['input', 'change']) {
    root.addEventListener(type, ({ target }) => {
      if (!target.form) return;
      last.set(target.form, target);
      update(target.form);
    });
  }
  // An htmx form stays on the page, so what it saved is remembered here.
  root.addEventListener('htmx:beforeRequest', ({ target }) => {
    if (target.tagName !== 'FORM') return;
    const values = fieldsOf(target).map(el => [el, isChoice(el) ? el.checked : el.tagName === 'SELECT' ? el.selectedIndex : el.value]);
    sent.set(target, { values, focused: document.activeElement === saveOf(target) });
  });
  root.addEventListener('htmx:afterRequest', ({ target, detail }) => {
    const request = sent.get(target);
    if (!request) return;
    if (detail.successful && detail.target.querySelector('.ui-alert-done')) request.values.forEach(keep);
    update(target);
    // The button is disabled while the request goes, and may be gone after it: the focus goes back, or to what was changed.
    if (!request.focused || ![document.body, saveOf(target)].includes(document.activeElement)) return;
    const save = saveOf(target);
    (save.hidden ? last.get(target) ?? fieldsOf(target)[0] : save).focus();
  });
  window.addEventListener('pageshow', updateAll);
  updateAll();
}
