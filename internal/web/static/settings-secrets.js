// Settings → Secrets: the add/change form's kind tabs and the Change button.
const page = document.getElementById('add-provider');
if (page) {
  const form = page.querySelector('form');
  const kindInput = document.getElementById('provider-kind');
  const nameInput = document.getElementById('provider-name');
  const idInput = document.getElementById('provider-id');
  const submit = form.querySelector('button[type="submit"]');
  const opener = document.querySelector('[data-opens][aria-controls="add-provider"]');
  const tabs = [...page.querySelectorAll('[role="tab"]')];
  const fieldsets = { vault: document.getElementById('provider-vault'), infisical: document.getElementById('provider-infisical') };
  const set = (name, value) => { const el = form.querySelector(`[name="${name}"]`); if (el) el.value = value ?? ''; };

  function choose(kind, focus) {
    kindInput.value = kind;
    for (const tab of tabs) {
      const chosen = tab.dataset.kind === kind;
      tab.setAttribute('aria-selected', String(chosen));
      tab.tabIndex = chosen ? 0 : -1;
    }
    for (const [k, fs] of Object.entries(fieldsets)) {
      fs.hidden = k !== kind;
      fs.disabled = k !== kind;
    }
    if (focus) page.querySelector(`#provider-tab-${kind}`)?.focus({ preventScroll: true });
  }

  for (const tab of tabs) {
    tab.addEventListener('click', () => choose(tab.dataset.kind, false));
    tab.addEventListener('keydown', event => {
      if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
      const at = tabs.indexOf(tab);
      const to = { ArrowLeft: at - 1, ArrowRight: at + 1, Home: 0, End: tabs.length - 1 }[event.key];
      if (to === undefined) return;
      event.preventDefault();
      choose(tabs[(to + tabs.length) % tabs.length].dataset.kind, true);
    });
  }

  function reset() {
    idInput.value = '';
    nameInput.value = '';
    nameInput.disabled = false;
    set('endpoint', '');
    set('mount', 'kv');
    set('path_prefix', '');
    set('project_id', '');
    set('environment', '');
    set('folder', '');
    set('token', '');
    set('client_id', '');
    set('client_secret', '');
    set('ca_pem', '');
    submit.textContent = 'Add';
    choose('vault', false);
  }

  // Opening "Add provider" always starts from nothing; closing keeps nothing.
  opener?.addEventListener('click', () => {
    if (opener.getAttribute('aria-expanded') !== 'true') reset();
  }, true);

  for (const button of document.querySelectorAll('[data-provider-change]')) {
    button.addEventListener('click', () => {
      const kind = button.dataset.kind;
      idInput.value = button.dataset.id;
      nameInput.value = button.dataset.id;
      nameInput.disabled = true; // its name is its identity: a change keeps it
      set('endpoint', button.dataset.endpoint);
      set('ca_pem', button.dataset.caPem);
      if (kind === 'vault') {
        set('mount', button.dataset.mount);
        set('path_prefix', button.dataset.pathPrefix);
        set('token', '');
      } else {
        set('project_id', button.dataset.projectId);
        set('environment', button.dataset.environment);
        set('folder', button.dataset.folder);
        set('client_id', '');
        set('client_secret', '');
      }
      submit.textContent = 'Save';
      choose(kind, false);
      page.hidden = false;
      opener?.setAttribute('aria-expanded', 'true');
      page.scrollIntoView({ block: 'nearest' });
      nameInput.focus();
    });
  }
}
