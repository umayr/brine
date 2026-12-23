// The schema's words about a name: on hover, with F1, or from the Help button.
import { hoverTooltip, keymap, ViewPlugin } from '@codemirror/view';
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

const element = (tag, className, text) => {
  const el = document.createElement(tag);
  if (className) el.className = className;
  if (text) el.textContent = text;
  return el;
};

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

// The panel under the editor. It follows the cursor while it is open.
const panels = new WeakMap();
export function helpPanel(view, host) {
  const panel = host.appendChild(element('div', 'ed-helppanel'));
  panel.hidden = true;
  panel.setAttribute('role', 'region');
  panel.setAttribute('aria-label', 'Help');
  panel.setAttribute('aria-live', 'polite');
  panel.addEventListener('keydown', event => {
    if (event.key !== 'Escape') return;
    panel.hidden = true;
    view.focus();
  });
  panels.set(view, panel);
}

function show(view) {
  const panel = panels.get(view);
  const help = helpAt(view.state, view.state.selection.main.head, true);
  panel.replaceChildren(help ? helpDom(view.state, help) : element('p', 'ed-help', 'No help here. Put the cursor on a setting.'));
  panel.hidden = false;
  panel.scrollIntoView({ block: 'nearest' });
}

export function toggleHelp(view) {
  const panel = panels.get(view);
  if (!panel) return false;
  if (panel.hidden) show(view); else panel.hidden = true;
  return true;
}

function closeHelp(view) {
  const panel = panels.get(view);
  if (!panel || panel.hidden) return false;
  panel.hidden = true;
  return true;
}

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
      if (panels.get(view) && !panels.get(view).hidden) queueMicrotask(() => show(view));
    }
  }),
];
