// The forms of the Variables tab's secrets.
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
  // A typed secret whose save has no panel for an answer: the field is emptied,
  // and only what the server itself said is taken for certain.
  for (const type of ['htmx:sendError', 'htmx:timeout', 'htmx:responseError']) {
    document.addEventListener(type, event => {
      const form = event.detail.elt;
      if (!form.matches('[data-typed-secret]')) return;
      const field = form.elements.namedItem('value');
      if (field) field.value = '';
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
      text.textContent = said ? xhr.responseText : 'Not known whether it was saved. Reload before relying on it.';
      result.replaceChildren(box);
      result.hidden = false;
    });
  }
})();
