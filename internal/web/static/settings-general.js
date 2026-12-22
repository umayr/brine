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
  const warning = get('warning');
  const token = get('token');
  const show = get('show');
  const regenerate = get('regenerate');
  const copy = get('copy');
  const hide = get('hide');
  const status = get('api-status');
  const login = '/login?next=%2Fsettings%2Fgeneral';
  const masked = token?.textContent;
  let request = null;
  let pending = null;

  const confirm = (action, fields = {}) => {
    const [title, message, label] = {
      update: ['Update sign-in?', 'Confirm your current password to update your sign-in. All browser sessions will be signed out.', 'Update'],
      show: ['Show API token', 'Confirm your current password to show this token.', 'Show'],
      invite_member: ['Invite member?', `Issue a one-time invitation for ${fields.member?.login}.`, 'Invite member'],
      list_members: ['List members', 'Review active members and pending invitations.', 'List members'],
      remove_member: ['Remove member?', 'Cancel the invitation or revoke this member’s future requests.', 'Remove member'],
      create_key: ['Create scoped API key?', fields.subject ? `Grant container inventory for stack ${fields.subject.stack} to member ${fields.subject.member_id} for one day. No other stack or operation is allowed.` : fields.no_expiry ? 'This metrics key has no end date: it works until you revoke it or change the owner credentials. Confirm your password to issue it.' : 'Confirm your password to issue the selected permissions.', 'Create key'],
      list_keys: ['List unexpired keys', 'Only key identifiers, permissions and expiration dates will be listed. A member-bound key can still be blocked by current access rules.', 'List keys'],
      revoke_key: ['Revoke scoped API key?', `Key ${fields.key_id} will stop working.`, 'Revoke key'],
      regenerate: ['Regenerate API token?', 'The old token stops working immediately. Update any scripts or integrations that use it.', 'Regenerate'],
    }[action];
    get('confirmation-title').textContent = title;
    get('confirmation-message').textContent = message;
    submit.textContent = label;
    submit.classList.toggle('ui-button-danger', action === 'regenerate');
    submit.classList.toggle('ui-button-primary', action !== 'regenerate');
    request = { action, ...fields };
    error.hidden = true;
    current.value = '';
    dialog.showModal();
  };

  const setToken = (value) => {
    if (!token) return;
    token.textContent = value || masked;
    if (value) token.removeAttribute('aria-label');
    else token.setAttribute('aria-label', 'Token hidden');
    show.hidden = Boolean(value);
    copy.hidden = hide.hidden = !value;
  };

  if (update) {
    const updateAvailability = () => {
      update.disabled = (username.readOnly || username.value === username.defaultValue)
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
      if (!username.readOnly && username.value !== username.defaultValue) fields.username = username.value;
      if (newPassword?.value) fields.new_password = newPassword.value;
      if (Object.keys(fields).length) confirm('update', fields);
    });
    for (const input of [newPassword, confirmPassword]) {
      input?.addEventListener('input', () => confirmPassword.setCustomValidity(''));
    }
  }

  if (token) {
    show.disabled = regenerate.disabled = false;
    show.addEventListener('click', () => confirm('show'));
    regenerate.addEventListener('click', () => confirm('regenerate'));
    hide.addEventListener('click', () => { setToken(''); show.focus(); });
    copy.addEventListener('click', async () => {
      try {
        await navigator.clipboard.writeText(token.textContent);
        status.textContent = 'Token copied.';
      } catch {
        status.textContent = 'Couldn’t copy automatically. Select the token to copy it.';
      }
    });
  }
  const members = get('member-form');
  const invite = get('invite');
  const clearInvite = () => { if (invite) { invite.querySelector('code').textContent = ''; invite.hidden = true; } };
  if (members) {
    const {role,stacks} = members.elements; const sync = () => { stacks.disabled = role.value === 'admin'; stacks.required = !stacks.disabled; }; role.addEventListener('change',sync); sync();
    members.addEventListener('submit',e=>{ e.preventDefault(); confirm('invite_member',{member:{login:members.elements.login.value,role:role.value,stacks:stacks.disabled?[]:stacks.value.split(',').map(s=>s.trim())}}); });
    invite.querySelector('button').addEventListener('click',clearInvite);
    get('list-members').addEventListener('click',()=>confirm('list_members'));
  }
  const keyForm = get('key-form');
  function memberReadKeyForm(m) {
    const form = document.createElement('form');
    const label = document.createElement('label'); label.textContent = 'Stack for member key ';
    const stack = document.createElement(m.role === 'admin' ? 'input' : 'select'); stack.required = true;
    if (m.role !== 'admin') for (const name of m.stacks || []) stack.add(new Option(name, name));
    label.append(stack); form.append(label);
    const issue = document.createElement('button'); issue.type = 'submit'; issue.textContent = 'Issue one-day inventory key'; form.append(issue);
    form.addEventListener('submit', e => { e.preventDefault(); confirm('create_key', {subject:{member_id:m.id, stack:stack.value}, scopes:['containers:list'], ttl_days:1}); });
    return form;
  }
  const keySecret = get('key-secret');
  function clearSecret() { if (keySecret) { keySecret.querySelector('code').textContent = ''; keySecret.hidden = true; } }
  function renderKey(k) {
    const li = document.createElement('li'); li.dataset.key = k.id;
    li.append(`${k.id} · ${k.scopes.join(', ')}${k.subject ? ` · member ${k.subject.member_id} · stack ${k.subject.stack}` : ''} · ${k.no_expiry ? 'no end date' : `expires ${new Date(k.expires).toLocaleString()}`} `);
    const revoke = document.createElement('button'); revoke.type = 'button'; revoke.className = 'ui-button ui-button-outline'; revoke.textContent = 'Revoke';
    revoke.addEventListener('click', () => confirm('revoke_key', {key_id:k.id})); li.append(revoke); get('key-list').append(li);
  }
  if (keyForm) {
    const submitKey = keyForm.querySelector('[type=submit]');
    keyForm.addEventListener('input', e => {
      // A metrics key has that permission alone.
      if (e.target.checked && e.target.name === 'scope') keyForm.querySelectorAll('[name=scope]').forEach(box => {
        if (box !== e.target && [box.value, e.target.value].includes('metrics:read')) box.checked = false;
      });
      submitKey.disabled = !keyForm.querySelector('[name=scope]:checked');
      // Only a metrics key may have no end date.
      const metrics = keyForm.querySelector('[value="metrics:read"]').checked;
      get('key-no-expiry').hidden = !metrics;
      if (!metrics) keyForm.elements.no_expiry.checked = false;
      keyForm.elements.ttl.disabled = keyForm.elements.no_expiry.checked;
    });
    keyForm.addEventListener('submit', e => { e.preventDefault(); const data = new FormData(keyForm); confirm('create_key', {scopes:data.getAll('scope'), ...(data.has('no_expiry') ? {no_expiry:true} : {ttl_days:Number(data.get('ttl'))})}); });
    get('list-keys').addEventListener('click', () => confirm('list_keys'));
    keySecret.querySelector('button').addEventListener('click', clearSecret);
  }
  window.addEventListener('pagehide', () => {
    clearSecret(); clearInvite();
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
      if (response.status === 401) {
        location.assign(login);
        return;
      }
      const result = await response.json();
      if (flight.signal.aborted) return;
      if (!response.ok) {
        error.textContent = result.error || 'Couldn’t verify the credential change. Check its status before retrying.';
        error.hidden = false;
        current.focus();
        return;
      }
      dialog.close();
      if (result.durability_uncertain) {
        warning.hidden = false;
        warning.textContent = ['create_key', 'revoke_key'].includes(payload.action)
          ? 'Brine could not confirm the key change was saved durably. All scoped API keys are blocked. Inspect the private credential and key files before restarting; verify active keys afterward.'
          : 'Brine could not confirm the credential change will survive a restart. Scoped keys are blocked. Check the credentials file before restarting.';
      }
      if (result.signed_out) {
        if (newPassword) newPassword.value = confirmPassword.value = '';
        if (!result.durability_uncertain) {
          location.replace(login);
        } else {
          for (const button of [update, show, regenerate]) if (button) button.disabled = true;
          setToken('');
          const link = document.createElement('a');
          link.href = login;
          link.textContent = 'Sign in again';
          warning.append(' ', link);
          link.focus();
        }
      } else if (payload.action === 'invite_member') {
        invite.querySelector('code').textContent=result.invite_token; invite.hidden=false; get('member-status').textContent='Invitation created.';
      } else if (payload.action === 'list_members') {
        const list=get('members'); list.replaceChildren(); for(const m of result.members){const li=document.createElement('li'), button=document.createElement('button'); li.append(`${m.login} · ${m.role} · ${m.pending?'pending':'active'} `); button.type='button';button.textContent='Remove';button.addEventListener('click',()=>confirm('remove_member',{member_id:m.id}));li.append(button);if(!m.pending)li.append(memberReadKeyForm(m));list.append(li);} get('member-status').textContent='Member list updated.';
      } else if (payload.action === 'remove_member') {
        get('members').replaceChildren(); clearInvite(); get('member-status').textContent='Member removed. List members to refresh.';
      } else if (payload.action === 'create_key') {
        renderKey(result.key); keySecret.querySelector('code').textContent = result.token; keySecret.hidden = false; get('key-status').textContent = result.durability_uncertain ? 'Key issued but blocked; see warning.' : 'Key created.';
      } else if (payload.action === 'list_keys') {
        get('key-list').replaceChildren(); result.keys.forEach(renderKey); get('key-status').textContent = `${result.keys.length} unexpired ${result.keys.length === 1 ? 'key' : 'keys'}.`;
      } else if (payload.action === 'revoke_key') {
        clearSecret(); for (const li of get('key-list').children) if (li.dataset.key === payload.key_id) { li.remove(); break; } get('key-status').textContent = result.durability_uncertain ? 'Revocation durability unconfirmed; all scoped keys blocked.' : 'Key revoked.';
      } else if (result.token) {
        setToken(result.token);
        status.textContent = payload.action === 'regenerate' ? 'Token regenerated. The old token no longer works.' : '';
        copy.focus();
      }
    } catch {
      if (flight.signal.aborted) return;
      error.textContent = payload.action === 'show'
        ? 'Couldn’t show the token. Try again.'
        : 'Couldn’t confirm the outcome. Reload and check before retrying.';
      error.hidden = false;
      current.focus();
    } finally {
      pending = null;
      submit.disabled = cancel.disabled = false;
    }
  });
})();
