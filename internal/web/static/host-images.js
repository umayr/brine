// Images across hosts: the pull dialog's Host select and removing an image. A
// change tells the page through the same notice banner as a container change.
(function () {
  function notice(title, text, tone) {
    document.body.dispatchEvent(new CustomEvent('brine-host-notice', { detail: { title, text, tone } }));
  }
  const dialog = document.getElementById('pull-modal');
  const form = document.getElementById('pull-form');
  const select = document.getElementById('pull-host');
  function target() {
    const remote = select && select.value !== 'local';
    form.setAttribute('action', remote ? `/web/hosts/${select.value}/images/pull` : '/web/images/pull');
    const creds = form.querySelector('[data-pull-creds]');
    if (creds) {
      // A paired host takes credentials; this host only if its engine does.
      const offered = remote || creds.dataset.pullCredsLocal === 'yes';
      creds.hidden = !offered;
      if (!offered) window.clearPullCredentials?.();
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

  document.body.addEventListener('click', event => {
    const button = event.target.closest('[data-image-remove]');
    if (!button || button.getAttribute('aria-disabled') === 'true') return;
    const { url, method, label, host } = button.dataset;
    const group = button.closest('[data-host-group]');
    window.confirmAction('Remove image', `Remove ${label}${host ? ' from ' + host : ''}?`, () => {
      fetch(url, { method, headers: window.brineHeaders ? window.brineHeaders() : {} })
        .then(res => {
          const trigger = res.headers.get('HX-Trigger');
          if (trigger) {
            try { const n = JSON.parse(trigger)['brine-host-notice']; if (n) notice(n.title, n.text, n.tone); } catch (_) { /* no notice */ }
          } else if (!res.ok) {
            notice('Not confirmed', 'Image removal could not be confirmed. Read the images again and check before trying again.', 'warn');
          } else {
            notice('', '');
          }
        })
        .catch(() => notice('Not confirmed', 'The result is unknown. Brine did not get an answer; read the images again before trying again.', 'warn'))
        .finally(() => {
          if (!group) return;
          // A refresh waits while focus is inside the rows; the removed row held it.
          if (group.contains(document.activeElement)) document.activeElement.blur();
          window.htmx?.trigger(group, 'inventory-refresh');
        });
    });
  });
})();
