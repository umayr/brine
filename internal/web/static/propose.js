// The Compose tab of a person who may propose changes: an editor for each of the
// stack's files. Only the files that were changed here are sent.
(() => {
  const root = document.getElementById('propose');
  const form = root?.querySelector('#propose-form');
  if (!form) return;
  let loading, sent = false, added = false;
  const load = () => loading ??= import(root.dataset.editor);
  const attached = new WeakSet();
  const areas = () => [...form.querySelectorAll('textarea[name]')];

  async function attach(area) {
    if (!area || attached.has(area)) return;
    attached.add(area);
    const { createBrinePklEditor } = await load();
    createBrinePklEditor(area, {
      minHeight: 'var(--editor-edit-height)',
      maxHeight: 'var(--editor-edit-height)',
      plain: !area.dataset.file.endsWith('.pkl'),
      readOnly: area.readOnly,
      file: area.dataset.file,
      schema: root.dataset.schema,
    });
  }

  function show(name) {
    for (const tab of form.querySelectorAll('[data-propose-tab]')) tab.setAttribute('aria-pressed', String(tab.dataset.proposeTab === name));
    for (const panel of form.querySelectorAll('[data-propose-file]')) {
      panel.hidden = panel.dataset.proposeFile !== name;
      if (!panel.hidden) attach(panel.querySelector('textarea'));
    }
  }

  const add = form.querySelector('[data-propose-add]');
  const row = form.querySelector('[data-propose-new]');
  const name = row.querySelector('input');
  function addFile() {
    const file = name.value.trim();
    if (!file) return name.focus();
    if (![...form.querySelectorAll('[data-propose-tab]')].some(tab => tab.dataset.proposeTab === file)) {
      const tab = Object.assign(document.createElement('button'), { type: 'button', className: 'nf-tab', textContent: file });
      tab.dataset.proposeTab = file;
      form.querySelector('.nf-tabs').append(tab);
      const area = Object.assign(document.createElement('textarea'), { className: 'ui-textarea ui-mono nf-textarea', name: 'file:' + file });
      area.setAttribute('aria-label', 'File contents: ' + file);
      area.dataset.file = file;
      // A new file is sent also while it is empty.
      area.dataset.drafted = '';
      const panel = document.createElement('div');
      panel.dataset.proposeFile = file;
      panel.append(area);
      form.append(panel);
      added = true;
    }
    name.value = '';
    row.hidden = true;
    add.setAttribute('aria-expanded', 'false');
    show(file);
  }
  add.addEventListener('click', () => {
    row.hidden = !row.hidden;
    add.setAttribute('aria-expanded', String(!row.hidden));
    if (!row.hidden) name.focus();
  });
  row.querySelector('button').addEventListener('click', addFile);
  name.addEventListener('keydown', event => {
    if (event.key !== 'Enter') return;
    event.preventDefault();
    addFile();
  });
  form.querySelector('.nf-tabs').addEventListener('click', event => {
    const tab = event.target.closest('[data-propose-tab]');
    if (tab) show(tab.dataset.proposeTab);
  });

  // Leave out what has the text the page came with. A file of the open proposal
  // is always sent, so that it stays part of it.
  form.addEventListener('htmx:configRequest', event => {
    for (const area of areas()) {
      if (area.value === area.defaultValue && !('drafted' in area.dataset)) delete event.detail.parameters[area.name];
    }
  });
  root.addEventListener('htmx:beforeOnLoad', event => {
    if (event.detail.xhr.getResponseHeader('HX-Redirect')) sent = true;
  });
  const typed = () => added || areas().some(area => area.value !== area.defaultValue);
  window.addEventListener('beforeunload', event => {
    if (!sent && typed()) event.preventDefault();
  });
  // What the page asked by itself does not move text that is being written.
  root.addEventListener('htmx:beforeSwap', event => {
    if (event.detail.requestConfig.elt.matches('[data-propose-kept]') && typed()) event.detail.shouldSwap = false;
  });

  attach(form.querySelector('[data-propose-file]:not([hidden]) textarea'));
})();
