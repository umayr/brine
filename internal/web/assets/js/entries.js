// What is wrong with an entry of a form with data-entries is said under that entry, never in the browser's own bubble:
// what the browser refuses before the form is sent, and what the server's answer names with data-entry (refused-entries).
import { reveal } from './opens.js';

function say(field, words) {
  const row = field.closest('.ui-field-row') || field.parentElement;
  const id = `${field.id}-wrong`;
  const line = document.getElementById(id) || document.createElement('p');
  line.id = id;
  line.className = 'ui-field-row-wrong';
  line.setAttribute('role', 'alert');
  line.textContent = words;
  row.append(line);
  field.setAttribute('aria-invalid', 'true');
  const described = (field.getAttribute('aria-describedby') || '').split(' ').filter(Boolean);
  if (!described.includes(id)) field.setAttribute('aria-describedby', [...described, id].join(' '));
  reveal(field);
}

function unsay(field) {
  const id = `${field.id}-wrong`;
  if (!document.getElementById(id)) return;
  document.getElementById(id).remove();
  field.removeAttribute('aria-invalid');
  const described = field.getAttribute('aria-describedby').split(' ').filter(other => other !== id);
  if (described.length) field.setAttribute('aria-describedby', described.join(' '));
  else field.removeAttribute('aria-describedby');
}

const words = field => field.validity.valueMissing ? 'Needed' : field.title || field.validationMessage;
const entries = field => field.form?.hasAttribute('data-entries') && field.id;

document.addEventListener('invalid', event => {
  const field = event.target;
  if (!entries(field)) return;
  event.preventDefault();
  // A choice of several is said once, under all of them.
  if (field.type === 'radio' && field.form.elements[field.name][0] !== field) return;
  say(field, words(field));
  if (field.form.querySelector(':invalid:not(fieldset)') === field) field.focus();
}, true);

document.addEventListener('input', event => {
  if (!entries(event.target)) return;
  for (const field of event.target.form.elements) if (field.id && field.name === event.target.name) unsay(field);
});

document.addEventListener('htmx:afterSwap', event => {
  const form = event.detail.requestConfig?.elt?.closest?.('form[data-entries]');
  const answer = event.detail.target;
  if (!form || !answer.querySelector('[data-entry]')) return;
  let first;
  for (const problem of answer.querySelectorAll('[data-entry]')) {
    const field = form.elements[problem.dataset.entry];
    if (!field?.id) continue;
    say(field, problem.textContent);
    first ??= field;
    problem.remove();
  }
  if (!answer.querySelector('[data-entry]')) answer.replaceChildren();
  first?.focus();
});
