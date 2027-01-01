// New stack: an app's form is read when the app is first opened, and the editor when the first file needs it.
const page = document.getElementById('new-stack');
const byId = id => document.getElementById(id);

// ---------------------------------------------------------------- tabs

const list = page.querySelector('[role="tablist"]');
const tabs = [...list.querySelectorAll('[role="tab"]')];

function choose(next) {
  for (const tab of tabs) {
    const chosen = tab === next;
    tab.setAttribute('aria-selected', String(chosen));
    tab.tabIndex = chosen ? 0 : -1;
    byId(tab.getAttribute('aria-controls')).hidden = !chosen;
  }
  next.focus({ preventScroll: true });
  if (next.dataset.way === 'pkl') attachPkl();
  if (location.pathname !== '/stacks/new') return;
  const url = new URL(location.href);
  if (next === tabs[0]) url.searchParams.delete('source');
  else url.searchParams.set('source', next.dataset.way);
  history.replaceState(history.state, '', url);
}

list.addEventListener('click', event => {
  const tab = event.target.closest('[role="tab"]');
  if (tab) choose(tab);
});
list.addEventListener('keydown', event => {
  const at = tabs.indexOf(event.target.closest('[role="tab"]'));
  if (at < 0 || event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
  const to = { ArrowLeft: at - 1, ArrowRight: at + 1, Home: 0, End: tabs.length - 1 }[event.key];
  if (to === undefined) return;
  event.preventDefault();
  choose(tabs.at(to % tabs.length));
});

// ---------------------------------------------------------------- apps

const formless = panel => !panel.querySelector('form');

async function readForm(tile, panel) {
  if (panel.hasAttribute('aria-busy') || !formless(panel)) return;
  panel.setAttribute('aria-busy', 'true');
  panel.textContent = 'Reading…';
  await htmx.ajax('GET', tile.dataset.form, { target: panel, swap: 'innerHTML' }).catch(() => {});
  panel.removeAttribute('aria-busy');
  if (!formless(panel)) return;
  const { box, text } = BrineUI.alert(document, 'unknown', 'alert');
  text.textContent = 'Not read. Close it and open it again.';
  panel.replaceChildren(box);
}

document.addEventListener('click', event => {
  const opener = event.target.closest?.('#new-stack [data-opens-one]');
  if (opener?.getAttribute('aria-expanded') !== 'true') return;
  if (opener.dataset.form) readForm(opener, byId(opener.getAttribute('aria-controls')));
});

// ---------------------------------------------------------------- bring in

for (const form of page.querySelectorAll('[data-new-bring]')) {
  form.addEventListener('change', () => {
    const count = form.querySelectorAll('[name="project"]:checked').length;
    form.querySelector('[data-count]').textContent = count;
    form.querySelector('[type="submit"]').disabled = count === 0;
  });
}

// ---------------------------------------------------------------- Git

byId('git-auto-deploy').addEventListener('change', event => { byId('poll-row').hidden = !event.target.checked; });

// ---------------------------------------------------------------- the editor

let editor;
const loadEditor = () => editor ??= import(page.dataset.editor);

async function attachEditor(textarea) {
  const { createBrinePklEditor } = await loadEditor();
  if (!textarea.isConnected) return;
  const panel = textarea.closest('.nf-panel');
  const name = panel.querySelector('input[name="filename"]')?.value;
  panel.editor = createBrinePklEditor(textarea, {
    minHeight: 'var(--editor-new-min-height)',
    snippets: JSON.parse(byId('pkl-source').dataset.snippets),
    schema: page.dataset.schema,
    plain: Boolean(name) && !name.endsWith('.pkl'),
    file: name,
  });
}

// ---------------------------------------------------------------- Compose

const compose = byId('compose-source');
const converted = byId('compose-result');
const note = byId('compose-file-note');
const boxes = byId('compose-env-boxes');

async function readFile(input, area) {
  const [chosen] = input.files;
  if (!chosen) return;
  converted.textContent = '';
  if (chosen.size > 1 << 20) {
    note.textContent = `${chosen.name} is larger than 1 MiB and was not read.`;
    return;
  }
  try {
    area.value = await chosen.text();
    area.dispatchEvent(new Event('input', { bubbles: true }));
    note.textContent = `Read ${chosen.name}.`;
  } catch {
    note.textContent = `${chosen.name} could not be read.`;
  }
}

// Quadlet files go into one box, each under a line with its name, which is how
// the server tells them apart. As the server does, the first line that is not
// blank or a comment says whether the text is Quadlet.
const quadletName = /\.(container|pod|volume|network|kube|build|image|timer)$/i;
const isQuadlet = text => /^\[(Unit|Container|Pod|Volume|Network|Kube|Build|Image|Artifact|Service|Install|Quadlet|Timer)\]\s*$|^==> .+ <==$/.test(
  text.split('\n').map(line => line.trim()).find(line => line && !'#;'.includes(line[0])) ?? '');

async function readSources(files) {
  const area = byId('compose-text');
  if (!files.some(file => quadletName.test(file.name))) {
    if (files.length === 1) return readFile({ files }, area);
    if (!files.length) return;
    converted.textContent = '';
    note.textContent = 'Choose one Compose file, or Quadlet files.';
    return;
  }
  converted.textContent = '';
  if (files.length > 100 || files.reduce((size, file) => size + file.size, 0) > 1 << 20) {
    note.textContent = 'The files are more than 100 or larger than 1 MiB together, and were not read.';
    return;
  }
  try {
    const texts = await Promise.all(files.map(async file => `# ${file.name}\n${(await file.text()).replace(/\n*$/, '\n')}`));
    area.value = texts.join('\n');
    area.dispatchEvent(new Event('input', { bubbles: true }));
    note.textContent = files.length === 1 ? `Read ${files[0].name}.` : `Read ${files.length} files.`;
  } catch {
    note.textContent = 'The files could not be read.';
  }
}

// The form asks a running stack what it was made with.
function askFor() {
  const quadlet = isQuadlet(byId('compose-text').value);
  const running = compose.elements.running.value === 'yes';
  compose.querySelector('[data-compose-project]').hidden = quadlet || !running;
  compose.querySelector('[data-quadlet-folder]').hidden = !quadlet || !running;
  for (const part of compose.querySelectorAll('[data-compose-only]')) part.hidden = quadlet;
  for (const part of compose.querySelectorAll('[data-quadlet-only]')) part.hidden = !quadlet;
  compose.querySelector('label[for="compose-text"]').textContent = quadlet ? 'Quadlet files' : 'Compose file';
}

// A recipe shown is of what was converted; a change above takes it away.
compose.addEventListener('input', () => { converted.textContent = ''; askFor(); });
compose.addEventListener('change', askFor);
byId('compose-file').addEventListener('change', event => readSources([...event.target.files]));
const source = compose.querySelector('[data-compose-source]');
source.addEventListener('dragover', event => {
  if (event.dataTransfer.types.includes('Files')) event.preventDefault();
});
source.addEventListener('drop', event => {
  if (!event.dataTransfer.files.length) return;
  event.preventDefault();
  readSources([...event.dataTransfer.files]);
});
boxes.addEventListener('change', event => {
  if (event.target.matches('[data-env-choose]')) readFile(event.target, event.target.closest('[data-env-file]').querySelector('textarea'));
});
converted.addEventListener('htmx:afterSwap', event => {
  if (event.target !== converted) return;
  // One box per env file the conversion named; what is in a box stays.
  const asked = converted.querySelector('[data-compose-env]');
  if (asked) {
    const held = new Map([...boxes.children].map(box => [box.dataset.envFile, box]));
    const next = [...asked.children].map(box => held.get(box.dataset.envFile) || box);
    boxes.replaceChildren(...next);
    asked.remove();
    byId('compose-env').hidden = next.length === 0;
  }
  const recipe = converted.querySelector('[data-compose-recipe]');
  if (recipe) attachEditor(recipe);
  converted.querySelector('#compose-create-button')?.focus();
});

// ---------------------------------------------------------------- Pkl

const pkl = byId('pkl-source');
const main = byId('nf-panel-0');
const mainText = main.querySelector('textarea');
let files = 1;
let active = 0;
let attached = false;

async function attachPkl() {
  if (attached) return;
  attached = true;
  const { bindBlockMenu } = await loadEditor();
  bindBlockMenu(insertBlock);
  await attachEditor(mainText);
}

function stripPklComments(src) {
  let out = '';
  let inLineComment = false;
  let inBlockComment = false;
  let inString = false;
  let escaped = false;

  for (let i = 0; i < src.length; i++) {
    const ch = src[i];
    const next = src[i + 1];
    if (inLineComment) {
      if (ch === '\n') {
        inLineComment = false;
        out += ch;
      }
      continue;
    }
    if (inBlockComment) {
      if (ch === '*' && next === '/') {
        inBlockComment = false;
        i++;
      }
      continue;
    }
    if (inString) {
      out += ch;
      if (escaped) {
        escaped = false;
      } else if (ch === '\\') {
        escaped = true;
      } else if (ch === '"') {
        inString = false;
      }
      continue;
    }
    if (ch === '/' && next === '/') {
      inLineComment = true;
      i++;
      continue;
    }
    if (ch === '/' && next === '*') {
      inBlockComment = true;
      i++;
      continue;
    }
    if (ch === '"') inString = true;
    out += ch;
  }
  return out;
}

function warnEngine() {
  const declared = stripPklComments(mainText.value).match(/\bengine\s*=\s*"(docker|podman)"/m)?.[1];
  const other = declared && declared !== page.dataset.engine;
  if (other) byId('local-engine-warning-text').textContent = `This Pkl declares ${declared}, but Brine is running against ${page.dataset.engine}. Change the recipe's engine before deploying.`;
  byId('local-engine-warning').hidden = !other;
}
mainText.addEventListener('input', warnEngine);

function showFile(index) {
  active = index;
  for (const tab of pkl.querySelectorAll('.nf-tab')) tab.setAttribute('aria-pressed', String(Number(tab.dataset.idx) === index));
  for (const panel of pkl.querySelectorAll('.nf-panel')) panel.hidden = Number(panel.dataset.idx) !== index;
  // The blocks are Pkl.
  const plain = !byId(`nf-panel-${index}`).querySelector('input[name="filename"]').value.endsWith('.pkl');
  pkl.querySelector('[data-blocks-button]').hidden = plain;
  if (plain) pkl.querySelector('[data-blocks-menu]').hidden = true;
}

function askName(open) {
  byId('nf-add-file').setAttribute('aria-expanded', String(open));
  byId('nf-add-row').hidden = !open;
  byId('nf-new-name').value = '';
  byId(open ? 'nf-new-name' : 'nf-add-file').focus();
}

function addFile() {
  let name = byId('nf-new-name').value.trim();
  if (!name) return;
  // A name with an extension is kept as typed, such as nginx.conf.
  if (!name.includes('.')) name += '.pkl';
  const index = files++;

  // Selecting and removing a file are separate keyboard actions.
  const controls = document.createElement('div');
  controls.className = 'nf-file';
  const tab = document.createElement('button');
  tab.type = 'button';
  tab.className = 'nf-tab';
  tab.dataset.idx = index;
  tab.setAttribute('aria-controls', `nf-panel-${index}`);
  tab.textContent = name;
  tab.addEventListener('click', () => showFile(index));
  const remove = document.createElement('button');
  remove.type = 'button';
  remove.className = 'ui-button ui-button-ghost ui-button-xs nf-remove';
  remove.textContent = '×';
  remove.setAttribute('aria-label', `Remove ${name}`);
  controls.append(tab, remove);
  byId('nf-tabs').append(controls);

  const panel = document.createElement('div');
  panel.id = `nf-panel-${index}`;
  panel.className = 'nf-panel';
  panel.dataset.idx = index;
  const fields = BrineUI.createFileFields(document, name);
  panel.append(fields.input, fields.textarea);
  byId('nf-panels').append(panel);
  remove.addEventListener('click', () => {
    controls.remove();
    panel.editor?.destroy();
    panel.remove();
    if (active === index) showFile(0);
    pkl.querySelector(`.nf-tab[data-idx="${active}"]`).focus();
  });
  attachEditor(fields.textarea);
  askName(false);
  showFile(index);
  tab.focus();
}

pkl.querySelector('.nf-tab').addEventListener('click', () => showFile(0));
byId('nf-add-file').addEventListener('click', () => askName(true));
byId('nf-confirm-add').addEventListener('click', addFile);
byId('nf-cancel-add').addEventListener('click', () => askName(false));
byId('nf-add-row').addEventListener('keydown', event => {
  if (event.key === 'Escape') askName(false);
  else if (event.key === 'Enter' && event.target.id === 'nf-new-name') addFile();
  else return;
  event.preventDefault();
  event.stopPropagation();
});

async function insertBlock(slug) {
  const answer = await fetch('/api/recipes/' + slug);
  if (!answer.ok) { showToast('Failed to load building block', 'error'); return; }
  const { body } = await answer.json();
  const view = byId(`nf-panel-${active}`)?.editor;
  if (!view) return;
  const at = view.state.selection.main.head;
  const text = (at > 0 && view.state.sliceDoc(at - 1, at) !== '\n' ? '\n' : '') + body;
  view.dispatch({ changes: { from: at, insert: text + '\n' }, selection: { anchor: at + text.length + 1 } });
  view.focus();
}

// The starter's name follows the stack's name until a person edits it. The server enforces the same rule.
let named = 'my-app';
byId('local-stack-name').addEventListener('input', event => {
  const view = main.editor;
  const text = view ? view.state.doc.toString() : mainText.value;
  const at = text.search(new RegExp(`name\\s*=\\s*"${named}"`));
  if (at < 0) return;
  const from = text.indexOf('"', at) + 1;
  const safe = event.target.value.trim().replace(/[^A-Za-z0-9_-]/g, '');
  if (view) view.dispatch({ changes: { from, to: from + named.length, insert: safe } });
  else mainText.value = text.slice(0, from) + safe + text.slice(from + named.length);
  named = safe;
});

if (!byId('new-pkl').hidden) attachPkl();
