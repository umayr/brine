(() => {
  const get = (id) => document.getElementById('general-' + id);
  const signin = get('signin');
  const username = get('user');
  const newPassword = get('new-password');
  const confirmPassword = get('confirm-password');
  const update = signin.querySelector('button[type=submit]');
  const dialog = get('confirmation');
  const current = get('current-password');
  const submit = get('submit');
  const cancel = get('cancel');
  const error = get('error');
  const errorText = get('error-text');
  const warning = get('warning');
  const warningText = get('warning-text');
  const regenerate = get('regenerate');
  const status = get('api-status');
  let login = '/login?next=%2Fsettings%2Fgeneral';
  let request = null;
  let pending = null;

  const confirm = (action, fields = {}) => {
    const [title, message, label] = {
      update: ['Update sign-in?', 'This signs out every browser session and revokes the metrics key. Your API token stays the same.', 'Update'],
      create_metrics_key: ['Create metrics key?', 'Any earlier metrics key stops working.', 'Create key'],
      revoke_metrics_key: ['Revoke metrics key?', 'Prometheus can no longer read /metrics with it.', 'Revoke key'],
      regenerate: ['Regenerate API token?', 'The old token stops working immediately. Update any scripts or integrations that use it.', 'Regenerate'],
    }[action];
    get('confirmation-title').textContent = title;
    get('confirmation-message').textContent = message;
    submit.textContent = label;
    // Red where an old token or key stops for good.
    const lost = action === 'regenerate' || action === 'revoke_metrics_key' || (action === 'create_metrics_key' && !get('revoke-key').hidden);
    submit.classList.toggle('ui-button-danger', lost);
    submit.classList.toggle('ui-button-primary', !lost);
    request = { action, ...fields };
    error.hidden = true;
    current.value = '';
    dialog.showModal();
  };

  // A key that was just made: shown until it is hidden or the page is left.
  const secret = (box) => {
    const show = (value) => {
      if (!box) return;
      const copy = box.querySelector('[data-copy]');
      box.querySelector('code').textContent = copy.dataset.copy = value;
      copy.querySelector('span').textContent = 'Copy';
      box.hidden = !value;
      if (value) copy.focus();
    };
    box?.querySelector('[data-hide]').addEventListener('click', () => { show(''); box.closest('.ui-field-row').querySelector('.ui-button').focus(); });
    return show;
  };
  const setToken = secret(get('token'));
  const showKey = secret(get('key'));

  if (update) {
    const updateAvailability = () => {
      update.disabled = (!username || username.value === username.defaultValue)
        && !newPassword?.value && !confirmPassword?.value;
    };
    signin.addEventListener('input', updateAvailability);
    updateAvailability();
    signin.addEventListener('submit', (event) => {
      event.preventDefault();
      if (newPassword && newPassword.value !== confirmPassword.value) {
        confirmPassword.setCustomValidity('The passwords don’t match.');
        confirmPassword.reportValidity();
        return;
      }
      const fields = {};
      if (username && username.value !== username.defaultValue) fields.username = username.value;
      if (newPassword?.value) fields.new_password = newPassword.value;
      if (Object.keys(fields).length) confirm('update', fields);
    });
    for (const input of [newPassword, confirmPassword]) {
      input?.addEventListener('input', () => confirmPassword.setCustomValidity(''));
    }
  }

  if (regenerate) {
    regenerate.disabled = false;
    regenerate.addEventListener('click', () => confirm('regenerate'));
  }
  const createKey = get('create-key');
  const revokeKey = get('revoke-key');
  function setKey(value) {
    if (createKey) {
      createKey.textContent = value ? 'Replace key' : 'Create key';
      createKey.classList.toggle('ui-button-danger', !!value);
      createKey.classList.toggle('ui-button-outline', !value);
    }
    revokeKey.hidden = !value;
    get('key-status').textContent = value ? 'Key created.' : 'Key revoked.';
    showKey(value || '');
  }
  // With /metrics off there is no Create key, only Revoke for a key made earlier.
  if (revokeKey) {
    revokeKey.disabled = false;
    revokeKey.addEventListener('click', () => confirm('revoke_metrics_key'));
    if (createKey) {
      createKey.disabled = false;
      createKey.addEventListener('click', () => confirm('create_metrics_key'));
    }
  }
  window.addEventListener('pagehide', () => {
    showKey('');
    pending?.abort();
    setToken('');
    if (dialog.open) dialog.close();
    request = null;
    current.value = '';
    if (newPassword) newPassword.value = confirmPassword.value = '';
  });
  dialog.addEventListener('cancel', (event) => { if (pending) event.preventDefault(); });
  cancel.addEventListener('click', () => dialog.close());
  dialog.addEventListener('close', () => {
    current.value = '';
    request = null;
  });

  dialog.querySelector('form').addEventListener('submit', async (event) => {
    event.preventDefault();
    if (!request || pending) return;
    const payload = { ...request, current_password: current.value };
    current.value = '';
    const flight = new AbortController();
    pending = flight;
    submit.disabled = cancel.disabled = true;
    error.hidden = true;
    try {
      const response = await fetch('/settings/general', {
        method: 'POST',
        headers: brineHeaders({ 'Content-Type': 'application/json', Accept: 'application/json' }),
        cache: 'no-store',
        signal: flight.signal,
        body: JSON.stringify(payload),
      });
      // ui.js is already on the way to sign-in.
      if (response.status === 401) return;
      const result = await response.json();
      if (flight.signal.aborted) return;
      if (!response.ok) {
        errorText.textContent = result.error || 'Couldn’t verify the credential change. Check its status before retrying.';
        error.hidden = false;
        current.focus();
        return;
      }
      dialog.close();
      if (result.durability_uncertain) {
        warning.hidden = false;
        warningText.textContent = 'Brine could not confirm the change will survive a restart. Check the credentials file before restarting.';
      }
      if (result.signed_out) {
        // Sign-in says what was changed.
        const changed = !payload.new_password ? 'username' : payload.username ? 'both' : 'password';
        login += '&changed=' + changed;
        if (newPassword) newPassword.value = confirmPassword.value = '';
        if (!result.durability_uncertain) {
          location.replace(login);
        } else {
          for (const button of [update, regenerate, createKey, revokeKey]) if (button) button.disabled = true;
          setToken('');
          const link = document.createElement('a');
          link.href = login;
          link.textContent = 'Sign in again';
          warningText.append(' ', link);
          link.focus();
        }
      } else if (payload.action === 'create_metrics_key' || payload.action === 'revoke_metrics_key') {
        setKey(result.token);
      } else if (result.token) {
        setToken(result.token);
        status.textContent = 'Token regenerated.';
      }
    } catch {
      if (flight.signal.aborted) return;
      errorText.textContent = 'Couldn’t confirm the outcome. Reload and check before retrying.';
      error.hidden = false;
      current.focus();
    } finally {
      pending = null;
      submit.disabled = cancel.disabled = false;
    }
  });
})();
