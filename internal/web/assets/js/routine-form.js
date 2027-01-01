// The routine form (ui/routine-form): steps are added, moved and removed in the page, and a step's chips are kept as its
// menu is ticked. Nothing is sent until Save.

const form = () => document.querySelector('[data-routine-form]');
const steps = () => [...form().querySelectorAll('[data-steps] > [data-step]')];

// Each step is numbered by its place, and the ends cannot go further.
function number() {
  const all = steps();
  all.forEach((step, i) => {
    step.querySelector('[data-step-num]').textContent = i + 1;
    for (const named of step.querySelectorAll('[data-step-named]')) {
      named.setAttribute('aria-label', named.getAttribute('aria-label').replace(/step \d+|Step \d+/, word => word.replace(/\d+/, i + 1)));
    }
    step.querySelector('[data-step-up]').setAttribute('aria-disabled', String(i === 0));
    step.querySelector('[data-step-down]').setAttribute('aria-disabled', String(i === all.length - 1));
  });
}

function addStep() {
  const key = Math.max(-1, ...steps().map(step => Number(step.dataset.step))) + 1;
  const holder = document.createElement('template');
  holder.innerHTML = form().querySelector('[data-blank-step]').innerHTML.replaceAll('__k__', key);
  const step = holder.content.firstElementChild;
  form().querySelector('[data-steps]').append(step);
  number();
  step.querySelector('[data-step-action]').focus();
}

function pressed(button) {
  const step = button.closest('[data-step]');
  if (button.matches('[data-add-step]')) {
    unsay('add-step');
    addStep();
    return;
  }
  if (button.getAttribute('aria-disabled') === 'true') return;
  if (button.matches('[data-step-up], [data-step-down]')) {
    if (button.matches('[data-step-up]')) step.previousElementSibling.before(step);
    else step.nextElementSibling.after(step);
    number();
    button.focus();
  } else if (button.matches('[data-step-remove]')) {
    const next = step.nextElementSibling || step.previousElementSibling;
    step.remove();
    number();
    (next?.querySelector('[data-step-action]') || form().querySelector('[data-add-step]')).focus();
  } else if (button.matches('[data-chip-remove]')) {
    const chip = button.closest('[data-chip]');
    const near = chip.nextElementSibling?.matches('[data-chip]') ? chip.nextElementSibling : chip.previousElementSibling;
    for (const box of step.querySelectorAll('[data-pick] input')) if (box.value === chip.dataset.chip) box.checked = false;
    chip.remove();
    (near?.querySelector('[data-chip-remove]') || step.querySelector('[data-step-stacks] [data-opens]')).focus();
  }
}

function unsay(name) {
  const field = form().elements[name];
  document.getElementById(`${name}-wrong`)?.remove();
  field?.removeAttribute('aria-invalid');
  field?.removeAttribute('aria-describedby');
}

// A stack ticked is the step's last; one unticked leaves it.
function picked(box) {
  const step = box.closest('[data-step]');
  const stacks = step.querySelector('[data-step-stacks]');
  const chip = [...stacks.querySelectorAll('[data-chip]')].find(one => one.dataset.chip === box.value);
  if (!box.checked) {
    chip?.remove();
    return;
  }
  const made = document.createElement('template');
  made.innerHTML = form().querySelector('[data-blank-chip]').innerHTML;
  const added = made.content.firstElementChild;
  added.dataset.chip = added.querySelector('input').value = box.value;
  added.querySelector('input').name = `on-${step.dataset.step}`;
  added.querySelector('span').textContent = box.dataset.name;
  added.querySelector('button').setAttribute('aria-label', `Remove ${box.dataset.name}`);
  stacks.querySelector('.ui-menu').before(added);
  unsay(`add-${step.dataset.step}`);
}

if (form()) {
  document.addEventListener('click', event => {
    const button = event.target.closest?.('[data-routine-form] button[type="button"]');
    if (button) pressed(button);
  });
  document.addEventListener('change', ({ target }) => {
    if (target.matches('[data-step-action]')) {
      const step = target.closest('[data-step]');
      step.querySelector('[data-step-stacks]').hidden = target.value === 'job';
      step.querySelector('[data-step-jobs]').hidden = target.value !== 'job';
      unsay(`add-${step.dataset.step}`);
      unsay(`job-${step.dataset.step}`);
    } else if (target.matches('[data-pick] input')) {
      picked(target);
    } else if (target.matches('[data-schedule-day]')) {
      const off = target.value === 'off';
      form().querySelector('[data-schedule-when]').hidden = off;
      form().elements.at.disabled = off;
    }
  });
  document.addEventListener('input', ({ target }) => {
    if (!target.matches('[data-picks-filter]')) return;
    const query = target.value.trim().toLowerCase();
    for (const row of target.closest('.ui-menu-pop').querySelectorAll('[data-pick]')) {
      row.hidden = !row.textContent.toLowerCase().includes(query) && !row.querySelector('input').checked;
    }
  });
  // Enter in a menu's filter or on a tick saves nothing.
  document.addEventListener('keydown', event => {
    if (event.key === 'Enter' && event.target.matches('[data-picks-filter], [data-pick] input')) event.preventDefault();
  });
}

// A routine's webhook (ui/routine-webhook): an address is written with the
// page's own origin, and a new secret is shown in a dialog that takes it along
// when it closes.
document.addEventListener('htmx:load', ({ detail: { elt } }) => {
  for (const copy of elt.querySelectorAll('[data-own-path] .ui-copy')) {
    const code = copy.querySelector('code');
    if (!code.textContent.startsWith('/')) continue;
    code.textContent = location.origin + code.textContent;
    copy.querySelector('[data-copy]').dataset.copy = code.textContent;
  }
  const dialog = elt.querySelector('[data-routine-secret]');
  if (!dialog) return;
  dialog.addEventListener('close', () => {
    dialog.remove();
    document.getElementById('routine-hook-remove')?.focus();
  });
  dialog.showModal();
});
