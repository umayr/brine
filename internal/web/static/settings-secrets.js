// Settings → Secrets: the add/change form's kind tabs and the Change button.
const page = document.getElementById('add-provider');
if (page) {
  const form = page.querySelector('form');
  const kindInput = document.getElementById('provider-kind');
  const nameInput = document.getElementById('provider-name');
  const idInput = document.getElementById('provider-id');
  const title = document.getElementById('secrets-add');
  const tabsBar = document.getElementById('provider-tabs');
  const submit = form.querySelector('button[type="submit"]');
  const opener = document.querySelector('[data-opens][aria-controls="add-provider"]');
  const tabs = [...page.querySelectorAll('[role="tab"]')];
  const fieldsets = { vault: document.getElementById('provider-vault'), infisical: document.getElementById('provider-infisical') };
  const vaultToken = document.getElementById('provider-vault-token');
  const infisicalClientID = document.getElementById('provider-infisical-client-id');
  const infisicalClientSecret = document.getElementById('provider-infisical-client-secret');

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

  const setField = (fieldset, name, value) => {
    const el = fieldset.querySelector(`[name="${name}"]`);
    if (el) el.value = value ?? '';
  };
  const clearCredential = () => {
    for (const el of [vaultToken, infisicalClientID, infisicalClientSecret]) el.value = '';
  };
  const credentialPlaceholder = (kind, text) => {
    if (kind === 'vault') vaultToken.placeholder = text;
    else { infisicalClientID.placeholder = text; infisicalClientSecret.placeholder = text; }
  };

  function reset() {
    idInput.value = '';
    nameInput.value = '';
    nameInput.disabled = false;
    title.textContent = 'Add a provider';
    tabsBar.hidden = false;
    setField(fieldsets.vault, 'endpoint', '');
    setField(fieldsets.vault, 'mount', 'kv');
    setField(fieldsets.vault, 'path_prefix', '');
    setField(fieldsets.infisical, 'endpoint', '');
    setField(fieldsets.infisical, 'project_id', '');
    setField(fieldsets.infisical, 'environment', '');
    setField(fieldsets.infisical, 'folder', '');
    clearCredential();
    credentialPlaceholder('vault', '');
    credentialPlaceholder('infisical', '');
    document.getElementById('provider-ca').value = '';
    submit.textContent = 'Add';
    choose('vault', false);
  }

  // Opening "Add provider" always starts from nothing.
  opener?.addEventListener('click', () => {
    if (opener.getAttribute('aria-expanded') !== 'true') reset();
  }, true);

  for (const button of document.querySelectorAll('[data-provider-change]')) {
    button.addEventListener('click', () => {
      const kind = button.dataset.kind;
      const fieldset = fieldsets[kind];
      idInput.value = button.dataset.id;
      nameInput.value = button.dataset.id;
      nameInput.disabled = true; // its name is its identity: a change keeps it
      title.textContent = `Change ${button.dataset.id}`;
      tabsBar.hidden = true; // the kind cannot change
      if (kind === 'vault') {
        setField(fieldset, 'endpoint', button.dataset.endpoint);
        setField(fieldset, 'mount', button.dataset.mount);
        setField(fieldset, 'path_prefix', button.dataset.pathPrefix);
      } else {
        setField(fieldset, 'endpoint', button.dataset.endpoint);
        setField(fieldset, 'project_id', button.dataset.projectId);
        setField(fieldset, 'environment', button.dataset.environment);
        setField(fieldset, 'folder', button.dataset.folder);
      }
      clearCredential();
      credentialPlaceholder(kind, button.dataset.needsCredential === 'true' ? '' : 'Saved');
      document.getElementById('provider-ca').value = button.dataset.caPem;
      submit.textContent = 'Save';
      choose(kind, false);
      page.hidden = false;
      opener?.setAttribute('aria-expanded', 'true');
      page.scrollIntoView({ block: 'nearest' });
      fieldset.querySelector('[name="endpoint"]').focus(); // the name cannot change
    });
  }

  // A refused save empties the credential fields: a token that failed is not
  // kept in the field.
  document.body.addEventListener('htmx:afterSwap', event => {
    if (event.target.id !== 'secrets-add-result' || !event.target.querySelector('.ui-alert-wrong')) return;
    clearCredential();
  });
}
