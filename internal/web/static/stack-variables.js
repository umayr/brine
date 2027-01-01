// The forms of the Variables tab's secrets. And staying on the stack's page once
// signed out, while something is typed there or in a proposal.
(() => {
  document.addEventListener('toggle', event => {
    const warning = event.target.querySelector('[data-insecure]');
    if (warning) warning.hidden = window.isSecureContext;
  }, true);
  document.addEventListener('change', event => {
    const { form } = event.target;
    if (event.target.matches('[data-shows-value]')) form.elements.namedItem('value').classList.toggle('variables-masked', !event.target.checked);
    // The fields of a binding are those of its connection's provider.
    if (event.target.matches('[data-binding-form] [name="connection"]')) {
      const { kind, folder } = event.target.selectedOptions[0].dataset;
      for (const set of form.querySelectorAll('[data-provider]')) set.hidden = set.disabled = set.dataset.provider !== kind;
      form.elements.namedItem('folder').value = folder || '/';
    }
  });
  // Enter saves a typed value, so that it does not end a password with a line
  // break; Shift+Enter makes one. A pasted value keeps its lines.
  document.addEventListener('keydown', event => {
    if (event.key !== 'Enter' || event.shiftKey || event.isComposing || !event.target.matches('[data-typed-secret] textarea')) return;
    event.preventDefault();
    // The button is off while a save runs, so a held key sends one.
    if (!event.repeat) event.target.form.querySelector('button').click();
  });
  // Says below form, or at the top of the tab, why nothing was saved.
  function say(form, words) {
    const at = form || document.getElementById('stack-variables-content');
    let note = at.nextElementSibling;
    if (!note?.matches('[data-not-saved]')) {
      note = Object.assign(document.createElement('div'), { role: 'alert' });
      note.setAttribute('data-not-saved', '');
      at.after(note);
    }
    const { box, text } = BrineUI.alert(document, 'wrong', '');
    text.textContent = words;
    note.replaceChildren(box);
  }
  const proposal = () => document.getElementById('propose-form');
  const signedOut = () => proposal() ? 'Not proposed: you were signed out. Copy your text before you reload.' : 'Not saved: you were signed out. Copy what you typed before you reload.';
  // One notice for the whole page, fixed where every tab shows it.
  function stayed() {
    const toasts = document.getElementById('toasts');
    if (toasts.querySelector('[data-signed-out]')) return;
    const { box, text } = BrineUI.alert(document, 'wrong', 'alert');
    box.setAttribute('data-signed-out', '');
    text.textContent = signedOut();
    toasts.append(box);
  }
  // The form whose save is on its way, which the message goes below.
  let saving;
  document.addEventListener('brine:signed-out', event => {
    const fields = document.querySelectorAll('#panel-Variables input:not([type="hidden"], [type="checkbox"]), #panel-Variables textarea, #propose-form .nf-note, #propose-form textarea[name]');
    if (![...fields].some(field => field.value !== field.defaultValue)) return;
    event.preventDefault();
    stayed();
  });
  // A request that the page stayed for gets no other answer. It is told to
  // whatever waits for it, as a failure is, so that nothing goes on waiting.
  document.addEventListener('htmx:beforeOnLoad', event => {
    const { elt, xhr, target } = event.detail;
    if (!event.defaultPrevented || xhr.status !== 401 || !(document.getElementById('panel-Variables') || proposal())) return;
    // The proposal waits for nothing, and the notice has said why it failed.
    if (!elt.closest('#propose')) window.htmx.trigger(elt, 'htmx:responseError', { ...event.detail });
    for (const loading of target?.querySelectorAll('.stack-loading, p.ui-none[role="status"]') ?? []) loading.textContent = 'Not read: you were signed out.';
  });
  // A variable is saved in place, so that a refusal leaves what was typed. A save
  // that worked reads the page again, as the redirect of a plain form would.
  document.addEventListener('submit', async event => {
    const form = event.target;
    if (event.defaultPrevented || !form.matches('#panel-Variables form.variables-row')) return;
    event.preventDefault();
    if (saving) return;
    saving = form;
    try {
      // Not form.action, which the buttons of that name hide.
      const response = await fetch(form.getAttribute('action'), { method: 'POST', body: new URLSearchParams(new FormData(form, event.submitter)), redirect: 'manual' });
      if (response.type === 'opaqueredirect') {
        history.replaceState(null, '', location.pathname + '#variables');
        location.reload();
        return;
      }
      if (response.status === 401) stayed();
      else {
        const answer = await response.text();
        const page = new DOMParser().parseFromString(answer, 'text/html');
        // The tab's own refusal, before any other alert of the page.
        const alert = page.querySelector('#stack-variables-content .ui-alert-wrong') ?? page.querySelector('.ui-alert-wrong');
        const said = response.headers.get('Content-Type')?.startsWith('text/plain') ? answer : alert?.textContent;
        say(form, said?.trim() || 'Not saved. Brine gave no reason.');
      }
    } catch {
      say(form, 'Not known whether it was saved. Reload before relying on it.');
    }
    saving = null;
  });
  // A typed secret whose save has no panel for an answer: the field is emptied,
  // and only what the server itself said is taken for certain. A refusal of this
  // person keeps it.
  for (const type of ['htmx:sendError', 'htmx:timeout', 'htmx:responseError']) {
    document.addEventListener(type, event => {
      const form = event.detail.elt;
      if (!form.matches('[data-typed-secret]')) return;
      const field = form.elements.namedItem('value');
      const refused = type === 'htmx:responseError' && [401, 403].includes(event.detail.xhr.status);
      if (field && !refused) field.value = '';
      let result = form.querySelector('[data-typed-result]');
      if (!result) {
        result = document.createElement('div');
        result.setAttribute('data-typed-result', '');
        result.setAttribute('role', 'alert');
        form.append(result);
      }
      const xhr = event.detail.xhr;
      const said = type === 'htmx:responseError' && xhr.status < 500;
      const { box, text } = BrineUI.alert(document, said ? 'wrong' : 'unknown', '');
      text.textContent = said && xhr.status === 401 ? signedOut() : said ? xhr.responseText : 'Not known whether it was saved. Reload before relying on it.';
      result.replaceChildren(box);
      result.hidden = false;
    });
  }
})();
