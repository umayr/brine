// The second factor of the local login: asked for at sign-in, added on its own
// page, and changed under Settings → General.
(() => {
  const find = (selector, within = document) => within.querySelector(selector);
  const text = (buffer) => btoa(String.fromCharCode(...new Uint8Array(buffer)));
  const bytes = (value) => Uint8Array.from(atob(value), (c) => c.charCodeAt(0));
  const refs = (passkeys) => passkeys.map(({ id }) => ({ type: 'public-key', id: bytes(id) }));
  const here = (passkeys) => (window.PublicKeyCredential ? (passkeys || []).filter(({ host }) => host === location.hostname) : []);

  // sign asks for one of the passkeys that belong to this address.
  async function sign(challenge, passkeys) {
    const { rawId, response } = await navigator.credentials.get({ publicKey: {
      challenge: bytes(challenge), rpId: location.hostname, allowCredentials: refs(here(passkeys)), userVerification: 'preferred',
    } });
    return { id: text(rawId), client_data: text(response.clientDataJSON), authenticator_data: text(response.authenticatorData), signature: text(response.signature) };
  }

  function show(error, message) {
    find('.ui-alert-text', error).textContent = message;
    error.hidden = !message;
  }
  const noPasskey = 'The passkey was not used. Try again, or use a code.';

  const csrf = find('[data-factor-csrf]')?.dataset.factorCsrf;
  async function send(change) {
    let response;
    let result = {};
    try {
      response = await fetch('/settings/second-factor', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', Accept: 'application/json', 'X-CSRF-Token': csrf },
        cache: 'no-store',
        body: JSON.stringify(change),
      });
      result = await response.json();
    } catch {
      throw new Error('Couldn’t confirm the outcome. Reload and check before trying again.');
    }
    if (response.status === 401) location.assign('/login?signedout=1&next=' + encodeURIComponent(location.pathname));
    if (!response.ok) throw new Error(result.error || 'That did not work. Reload and check before trying again.');
    return result;
  }

  function showCodes(codes) {
    const box = find('#factor-recovery');
    find('ol', box).replaceChildren(...codes.map((code) => {
      const item = document.createElement('li');
      item.textContent = code;
      return item;
    }));
    box.hidden = false;
    find('[data-factor-copy]', box).onclick = async () => {
      let done = 'Copied.';
      try { await navigator.clipboard.writeText(codes.join('\n')); } catch { done = 'Couldn’t copy. Select the codes instead.'; }
      find('[data-factor-copied]', box).textContent = done;
    };
  }

  // A button that confirms with a passkey needs its challenge before it is
  // pressed: some browsers ask for the passkey only straight after a press.
  async function offerPasskey(button, use) {
    button.hidden = true;
    const asked = await send({ action: 'challenge' });
    button.hidden = !here(asked.passkeys).length;
    button.onclick = async () => {
      let passkey;
      try { passkey = await sign(asked.challenge, asked.passkeys); } catch { use(null); return; }
      use(passkey);
    };
  }

  const signIn = find('#factor-passkey');
  if (signIn) {
    const challenge = JSON.parse(signIn.dataset.challenge);
    const passkeys = JSON.parse(signIn.dataset.passkeys);
    signIn.hidden = !here(passkeys).length;
    const elsewhere = find('#factor-elsewhere');
    elsewhere.hidden = !signIn.hidden;
    elsewhere.textContent = window.PublicKeyCredential
      ? 'No passkey belongs to this address. Yours: ' + [...new Set(passkeys.map(({ host }) => host))].join(', ') + '.'
      : 'Passkeys need HTTPS, or localhost.';
    signIn.addEventListener('submit', async (event) => {
      event.preventDefault();
      try {
        signIn.elements.passkey.value = JSON.stringify(await sign(challenge, passkeys));
      } catch {
        show(find('[data-factor-error]'), noPasskey);
        return;
      }
      signIn.submit();
    });
  }

  const begin = find('#factor-begin');
  if (begin) {
    const error = find('[data-factor-error]');
    const prove = find('#factor-prove');
    const step = find('#factor-passkey-step');
    const add = find('button[type=submit]', prove);
    const { host } = begin.dataset;
    const possible = window.PublicKeyCredential && host === location.hostname;
    if (!possible) {
      begin.elements.kind[1].disabled = true;
      find('#factor-passkey-note').textContent = window.PublicKeyCredential && host
        ? 'For a passkey, open Brine at ' + host + '. If this is its address, have your proxy pass the Host header on.'
        : 'A passkey needs Brine opened by name over HTTPS, or at localhost.';
    }
    const kind = () => begin.elements.kind.value;
    let made = null;

    const start = async (proof) => {
      show(error, '');
      const name = kind();
      let asked;
      try { asked = await send({ action: name, ...proof }); } catch (failure) {
        show(error, failure.message);
        begin.elements.confirm.value = '';
        if (use) offerPasskey(use, confirm).catch(() => {});
        return;
      }
      begin.hidden = true;
      prove.hidden = false;
      const codes = name === 'add_codes';
      find('#factor-codes-setup').hidden = find('#factor-code-field').hidden = !codes;
      prove.elements.code.required = codes;
      prove.elements.name.placeholder = codes ? 'One-time codes' : 'Passkey';
      if (codes) {
        find('.factor-qr').src = 'data:image/svg+xml,' + encodeURIComponent(asked.qr);
        find('.factor-key code').textContent = asked.secret.match(/.{4}/g).join(' ');
        prove.elements.code.focus();
      } else {
        step.hidden = false;
        step.textContent = 'Your device asks twice: to make the passkey, and to check that it works.';
        add.textContent = 'Make the passkey';
        add.focus();
      }
      prove.onsubmit = (event) => { event.preventDefault(); finish(asked, codes); };
    };

    const finish = async (asked, codes) => {
      show(error, '');
      const change = { action: 'prove', name: prove.elements.name.value };
      if (codes) {
        change.code = prove.elements.code.value;
      } else if (!made) {
        try {
          const user = { id: bytes(asked.handle), name: asked.user, displayName: asked.user };
          const { rawId, response } = await navigator.credentials.create({ publicKey: {
            rp: { id: asked.host, name: 'Brine' }, user, challenge: bytes(asked.challenge), attestation: 'none',
            pubKeyCredParams: [{ type: 'public-key', alg: -7 }, { type: 'public-key', alg: -257 }],
            authenticatorSelection: { residentKey: 'preferred', userVerification: 'preferred' },
            excludeCredentials: refs(here(asked.passkeys)),
          } });
          made = { id: text(rawId), host: asked.host, key: text(response.getPublicKey()) };
        } catch {
          show(error, 'No passkey was made. A device that has one for this Brine makes no second.');
          return;
        }
        step.textContent = 'Made. Use it once, and it counts.';
        add.textContent = 'Check the passkey';
        add.focus();
        return;
      } else {
        change.public_key = made.key;
        try { change.passkey = await sign(asked.challenge, [made]); } catch {
          show(error, 'The passkey was not used, so it does not count yet. Try again.');
          return;
        }
      }
      add.disabled = true;
      try {
        const { recovery } = await send(change);
        if (!recovery) {
          location.assign('/settings/general');
          return;
        }
        prove.hidden = true;
        const cancel = find('#factor-cancel');
        if (cancel) cancel.hidden = true;
        find('.login-card h1').hidden = find('.login-intro').hidden = true;
        showCodes(recovery);
        find('#factor-recovery-title').focus();
      } catch (failure) {
        show(error, failure.message);
        prove.elements.code.value = '';
      } finally {
        add.disabled = false;
      }
    };

    const use = find('[data-factor-use]', begin);
    const confirm = (passkey) => (passkey ? start({ passkey }) : show(error, noPasskey));
    if (use) offerPasskey(use, confirm).catch(() => {});
    begin.addEventListener('submit', (event) => {
      event.preventDefault();
      const field = begin.elements.confirm;
      start({ [field.name]: field.value });
    });
  }

  const dialog = find('#factor-dialog');
  if (dialog && find('#factors [data-factor-action], #factor-required')) {
    const required = find('#factor-required');
    const error = find('[data-factor-error]', dialog);
    const field = find('#factor-confirm');
    const submit = find('[data-factor-submit]');
    const use = find('[data-factor-use]', dialog);
    let change = null;
    let busy = false;

    const ready = () => {
      field.value = '';
      field.focus();
      if (field.name === 'code') offerPasskey(use, (passkey) => (passkey ? run({ passkey }) : show(error, noPasskey))).catch(() => { use.hidden = true; });
    };
    const ask = (next, title, message, label) => {
      change = next;
      find('#factor-dialog-title').textContent = title;
      find('#factor-dialog-text').textContent = message;
      submit.textContent = label;
      const lost = next.action === 'remove' || next.action === 'recovery';
      submit.classList.toggle('ui-button-danger', lost);
      submit.classList.toggle('ui-button-primary', !lost);
      show(error, '');
      dialog.showModal();
      ready();
    };
    const run = async (proof) => {
      if (busy) return;
      busy = submit.disabled = true;
      show(error, '');
      try {
        const result = await send({ ...change, ...proof });
        if (result.signed_out) {
          location.assign('/login');
        } else if (result.recovery) {
          dialog.close();
          find('#factor-recovery-left').textContent = result.recovery.length;
          showCodes(result.recovery);
          find('#factor-recovery [data-factor-copy]').focus();
        } else {
          location.reload();
        }
      } catch (failure) {
        show(error, failure.message);
        ready();
      } finally {
        busy = submit.disabled = false;
      }
    };
    for (const button of document.querySelectorAll('#factors [data-factor-action]')) {
      button.addEventListener('click', () => {
        const { factorAction: action, id, name } = button.dataset;
        if (action === 'remove') ask({ action, id }, 'Remove ' + name + '?', 'It no longer signs you in. Confirm with any factor you have.', 'Remove');
        else ask({ action }, 'Make new recovery codes?', 'The earlier ones stop working. Confirm with any factor you have.', 'Make new codes');
      });
    }
    required.addEventListener('change', () => {
      const on = required.checked;
      ask({ action: on ? 'require' : 'optional' }, on ? 'Require a factor?' : 'Stop requiring a factor?',
        field.name === 'password' ? 'You are signed out, and add a factor when you sign in again.' : on ? 'The last factor can then not be removed.' : 'The factors you have stay, and are still asked for.',
        on ? 'Require' : 'Stop requiring');
    });
    find('[data-factor-cancel]').addEventListener('click', () => dialog.close());
    dialog.addEventListener('close', () => { required.checked = required.defaultChecked; field.value = ''; });
    find('form', dialog).addEventListener('submit', (event) => { event.preventDefault(); run({ [field.name]: field.value }); });
  }
})();
