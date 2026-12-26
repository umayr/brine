// The schema's words about a name: on hover, with F1, or from the Help button.
import { hoverTooltip, keymap, ViewPlugin } from '@codemirror/view';
import { element, opens, partId } from './dom.js';
import { blockAt, read, tokenAt } from './scan.js';
import { fileOf, modelOf } from './state.js';
import { plain } from './help-text.js';

const REFERENCE = 'https://github.com/umayr/brine/blob/main/dill/docs/recipe.md';
// Where the recipe reference tells of each class.
const SECTION = { DillConfig: 'config', Service: 'service', Volume: 'volume', Network: 'network', Job: 'job', ContainerSnapshot: 'containersnapshot', Port: 'mounts-ports-networking', VolumeMount: 'mounts-ports-networking', BindMount: 'mounts-ports-networking', TmpfsMount: 'mounts-ports-networking', NetworkAttachment: 'mounts-ports-networking', Device: 'limits-and-privileges' };

function about(state, token) {
  if (!token || token.t !== 'id') return null;
  const model = state.field(modelOf), info = read(state.doc);
  const at = info.tokens.indexOf(token);
  const span = { from: token.from, to: token.to, name: token.v };
  if (info.tokens[at - 1]?.v === 'new' && model.has(token.v)) return { ...span, cls: token.v, type: 'block', doc: model.classes[token.v].doc };
  const block = blockAt(info, token.from);
  if (block.set.get(token.v)?.keyTok.from !== token.from) return null;
  const cls = model.typeOf(block, state.field(fileOf)).cls;
  const p = cls && model.propOf(cls, token.v);
  return p ? { ...span, cls, type: model.literals(p.type) ? 'text' : model.label(p.type), doc: p.doc, p } : null;
}

// The name at a position, or the one that starts the statement it is in.
export function helpAt(state, pos, anywhere) {
  const info = read(state.doc);
  const here = tokenAt(info, pos) || tokenAt(info, pos + 1);
  const found = about(state, here);
  if (found || !anywhere) return found;
  const line = state.doc.lineAt(pos);
  const names = info.tokens.filter(t => t.t === 'id' && t.from >= line.from && t.from <= pos);
  for (let i = names.length - 1; i >= 0; i--) {
    const help = about(state, names[i]);
    if (help) return help;
  }
  return null;
}

export function helpDom(state, { name, cls, type, doc, p }) {
  const model = state.field(modelOf);
  const box = element('div', 'ed-help');
  const head = box.appendChild(element('p', 'ed-help-head'));
  head.append(element('b', '', name), ' ', element('span', '', type));
  if (doc) box.append(element('p', '', plain(doc)));
  const values = p && model.literals(p.type);
  if (values) box.append(element('p', 'ed-help-values', values.map(v => `"${v}"`).join('  ')));
  const foot = box.appendChild(element('p', 'ed-help-foot'));
  if (p?.def !== undefined) foot.append(`Default ${JSON.stringify(p.def)} · `);
  else if (p && model.required(p)) foot.append('Needed · ');
  const link = foot.appendChild(element('a', '', 'Recipe reference'));
  link.href = REFERENCE + (SECTION[cls] ? '#' + SECTION[cls] : '');
  link.target = '_blank';
  link.rel = 'noreferrer noopener';
  return box;
}

// The Help button and what it opens under the editor: the words about the
// setting at the cursor, which follow it, the keys and the schema's version.
const panels = new WeakMap();
export function helpPanel(view, tools, host, keys) {
  const panel = host.appendChild(element('div', 'ed-helppanel'));
  panel.id = partId();
  panel.hidden = true;
  panel.setAttribute('role', 'region');
  panel.setAttribute('aria-label', 'Help');
  const words = panel.appendChild(element('div'));
  words.setAttribute('aria-live', 'polite');
  const list = panel.appendChild(element('p', 'ed-keys'));
  for (const [key, what] of keys) {
    const item = list.appendChild(element('span'));
    item.append(element('kbd', 'ui-kbd', key), ` ${what}`);
  }
  const note = panel.appendChild(element('p', 'ed-schema'));
  const toggle = tools.appendChild(opens(panel.id, 'Help'));
  // Filled before the page's own handler shows it.
  toggle.addEventListener('click', () => fill(view));
  panels.set(view, { panel, words, note, toggle });
}

export function schemaNote(view, text) {
  const at = panels.get(view);
  if (at) at.note.textContent = text;
}

function fill(view) {
  const help = helpAt(view.state, view.state.selection.main.head, true);
  panels.get(view).words.replaceChildren(help ? helpDom(view.state, help) : element('p', 'ed-help', 'No help here. Put the cursor on a setting.'));
}

function toggleHelp(view) {
  const at = panels.get(view);
  if (!at) return false;
  at.toggle.click();
  if (!at.panel.hidden) at.panel.scrollIntoView({ block: 'nearest' });
  return true;
}

const closeHelp = view => !panels.get(view)?.panel.hidden && toggleHelp(view);

export const help = [
  hoverTooltip((view, pos) => {
    const found = helpAt(view.state, pos);
    return found && { pos: found.from, end: found.to, above: true, create: () => ({ dom: helpDom(view.state, found) }) };
  }),
  keymap.of([
    { key: 'F1', run: toggleHelp, preventDefault: true },
    { key: 'Escape', run: closeHelp },
  ]),
  ViewPlugin.fromClass(class {
    update(update) {
      if (!update.selectionSet && !update.docChanged) return;
      const { view } = update;
      if (panels.get(view)?.panel.hidden === false) queueMicrotask(() => fill(view));
    }
  }),
];
