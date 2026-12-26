// Images: the pull dialog and removing an image. A change tells the page through
// the same notice as a container change.
(function () {
  function notice(title, text, tone) {
    document.body.dispatchEvent(new CustomEvent('brine-host-notice', { detail: { title, text, tone } }));
  }
  const dialog = document.getElementById('pull-modal');
  const form = document.getElementById('pull-form');
  const select = document.getElementById('pull-host');
  function clearCredentials() {
    for (const id of ['pull-registry', 'pull-registry-user', 'pull-registry-password']) {
      const input = document.getElementById(id);
      if (input) input.value = '';
    }
  }
  dialog?.addEventListener('close', clearCredentials);
  form?.addEventListener('htmx:beforeSend', clearCredentials);
  function target() {
    const remote = select && select.value !== 'local';
    form.setAttribute('action', remote ? `/web/hosts/${select.value}/images/pull` : '/web/images/pull');
    const creds = form.querySelector('[data-pull-creds]');
    if (creds) {
      // A paired host takes credentials; this host only if its engine does.
      const offered = remote || creds.dataset.pullCredsLocal === 'yes';
      creds.hidden = !offered;
      if (!offered) clearCredentials();
    }
  }
  if (form && select) {
    // htmx fixed the path when it processed the form: say where this one goes.
    form.addEventListener('htmx:configRequest', event => {
      if (event.target === form) event.detail.path = form.getAttribute('action');
    });
    select.addEventListener('change', target);
    target();
    // A refusal is shown in the dialog like any other answer.
    document.body.addEventListener('htmx:beforeSwap', event => {
      const xhr = event.detail.xhr;
      if (event.detail.requestConfig?.elt === form && xhr.status >= 400 && xhr.status < 500 && xhr.getResponseHeader('X-Brine-Alert')) {
        event.detail.shouldSwap = true;
        event.detail.isError = false;
      }
    });
    // Whatever the answer, the images are read again: a pull that broke has an
    // unknown result, and the lists show what is there.
    form.addEventListener('htmx:afterRequest', event => {
      if (event.target !== form) return;
      document.querySelectorAll('[data-host-group]').forEach(group => window.htmx?.trigger(group, 'inventory-refresh'));
    });
  }

  const body = document.getElementById('images-body');
  document.body.addEventListener('click', event => {
    const button = event.target.closest('[data-image-remove]');
    if (!button) return;
    const { url, method, label, host } = button.dataset;
    const list = button.closest('[data-host-group]') || body;
    window.confirmAction('Remove image', `Remove ${label}${host ? ' from ' + host : ''}?`, async () => {
      const lost = () => notice('Not confirmed', 'The result is unknown. Read the images again before trying again.', 'warn');
      try {
        const res = await fetch(url, { method, headers: window.brineHeaders() });
        const said = JSON.parse(res.headers.get('HX-Trigger') || '{}')['brine-host-notice'];
        if (said) notice(said.title, said.text, said.tone);
        else if (res.ok) { notice('', ''); window.showToast('Image removed', 'success'); }
        // A refusal: nothing was removed, and the answer says why.
        else if (res.status >= 400 && res.status < 500) notice('Not removed', (await res.json()).error, 'warn');
        else lost();
      } catch { lost(); }
      // A refresh waits while focus is inside the rows; the removed row held it.
      if (list.contains(document.activeElement)) document.activeElement.blur();
      window.htmx?.trigger(list, 'inventory-refresh');
    });
  });
})();
