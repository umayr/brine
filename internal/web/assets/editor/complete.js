// What can be written where the cursor is.
import { acceptCompletion, autocompletion, closeCompletion, completionKeymap, completionStatus, hasNextSnippetField, selectedCompletionIndex, setSelectedCompletion, snippet, startCompletion } from '@codemirror/autocomplete';
import { insertNewlineAndIndent } from '@codemirror/commands';
import { Facet, Prec, StateEffect, StateField } from '@codemirror/state';
import { Decoration, EditorView, keymap, ViewPlugin, WidgetType } from '@codemirror/view';
import { blockAt, read, tokenAt } from './scan.js';
import { namesIn } from './model.js';
import { model, fileOf } from './state.js';
import { BLOCKS, COMMON, COMPOSE, ENTRY, PROPERTY, starts, template } from './words.js';
import { helpText } from './help-text.js';
import { listLook } from './look.js';

export const config = Facet.define({ combine: values => values[0] || {} });

const UNITS = {
  DataSize: [['mib', 'mebibytes'], ['gib', 'gibibytes'], ['kib', 'kibibytes']],
  Duration: [['s', 'seconds'], ['min', 'minutes'], ['ms', 'milliseconds'], ['h', 'hours']],
};
const SAMPLES = { DataSize: ['128.mib', '256.mib', '512.mib', '1.gib'], Duration: ['10.s', '30.s', '1.min', '5.min'] };

function namesFor(cls, prop) {
  if (cls === 'VolumeMount' && prop === 'volume') return ['volumes', 'declared volume'];
  if (cls === 'NetworkAttachment' && prop === 'network') return ['networks', 'declared network'];
  if ((cls === 'Dependency' && prop === 'service') || prop === 'networkOwner' || (cls === 'Job' && prop === 'dependsOn')) return ['services', 'service in this file'];
  if (((cls === 'UpHook' || cls === 'DownHook') && prop === 'job') || prop === 'afterJobs') return ['jobs', 'job in this file'];
  if (cls === 'SecretGrant' && prop === 'name') return ['secrets', 'declared secret'];
  return null;
}
const namesOf = (names, kind) => kind === 'networks' ? ['default', ...names.networks] : names[kind];

// Insert a template, and open the next list where there is something to pick.
function snippetOption(text, option, then) {
  const apply = snippet(template(text));
  return {
    ...option,
    apply: (view, completion, from, to) => {
      apply(view, completion, from, to);
      if (then) startCompletion(view);
    },
  };
}

function blockOption(cls, prefix) {
  const [text, detail] = BLOCKS[cls] || [`new ${cls} {\n\t\${}\n}`, ''];
  return snippetOption(prefix ? text : text.replace(/^new /, ''), { label: prefix ? `new ${cls}` : cls, type: 'class', detail });
}

function settingText(model, name, p) {
  const kind = model.container(p.type);
  if (PROPERTY[name] && !model.literals(p.type)) return PROPERTY[name];
  const expanded = model.expand(p.type);
  if (kind?.kind === 'map' || kind && !/^List</.test(expanded)) return `${name} {\n\t\${}\n}`;
  if (kind) return `${name} = List("\${}")`;
  if (model.classesOf(p.type).length === 1 && !expanded.includes('|')) return `${name} {\n\t\${}\n}`;
  if (model.literals(p.type) || /String|Reference|Name|Path|Target|User|Hostname/.test(expanded)) return `${name} = "\${}"`;
  return `${name} = \${}`;
}

// The settings of a block that are not written yet.
function settings(model, file, cls, block, typed, word) {
  const common = COMMON[cls] || [], out = [];
  const written = name => block.set.has(name) && block.set.get(name).keyTok.from !== typed;
  const inherits = block.partial || block.spread || (cls === 'DillConfig' && !file.whole);
  for (const [name, p] of Object.entries(model.propsOf(cls))) {
    if (p.fixed || written(name)) continue;
    const required = !inherits && model.required(p), at = common.indexOf(name);
    const kind = model.container(p.type);
    const then = !!model.literals(p.type) || p.type.startsWith('Boolean') || (kind?.kind === 'list' && !!model.classesOf(kind.of).length);
    out.push(snippetOption(settingText(model, name, p), {
      label: name, type: 'property', detail: (required ? 'needed · ' : '') + model.label(p.type), help: helpText(p),
      section: required ? { name: 'Needed', rank: 0 } : at >= 0 ? { name: 'Common', rank: 1 } : { name: 'More', rank: 2 },
      boost: at >= 0 ? 60 - at * 3 : required ? 70 : 0,
    }, then));
  }
  // Compose words, once someone has started to type one.
  if (word.length >= 3) {
    for (const [theirs, [ours, note]] of Object.entries(COMPOSE[cls] || {})) {
      if (!theirs.startsWith(word) || theirs === ours || ours.startsWith(word) && theirs !== word) continue;
      const option = out.find(o => o.label === ours);
      if (option) out.push({ ...option, label: theirs, displayLabel: ours, detail: 'Compose: ' + theirs, help: note || option.help, boost: 90, section: { name: 'Common', rank: 1 } });
    }
  }
  return out;
}

const value = (label, extra) => ({ label, type: 'enum', ...extra });

// Where the statement being typed starts, as tokens.
function statementAt(info, state, pos) {
  const line = state.doc.lineAt(pos);
  const out = [];
  let i = info.tokens.length - 1;
  // Tokens are in order: find the last that starts before the position.
  let low = 0;
  while (low <= i) { const mid = (low + i) >> 1; if (info.tokens[mid].from < pos) low = mid + 1; else i = mid - 1; }
  for (; i >= 0; i--) {
    const t = info.tokens[i];
    if (t.from < line.from || t.t === 'punct' && (t.v === '{' || t.v === '}' || t.v === ';')) break;
    if (t.t !== 'nl') out.unshift(t);
  }
  return out;
}

export function completionSource(context) {
  const { state, pos } = context;
  const options = state.facet(config);
  const file = state.field(fileOf);
  const info = read(state.doc);
  const around = tokenAt(info, pos);
  if (around?.t === 'comment' && (pos < around.to || !around.closed)) return null;

  const block = blockAt(info, pos), t = model.typeOf(block, file);
  const statement = statementAt(info, state, pos);
  const equals = statement.findIndex(x => x.v === '=');
  const prop = equals === 1 && statement[0].t === 'id' ? statement[0].v : null;
  const p = prop && t.cls ? model.propOf(t.cls, prop) : null;
  const before = state.sliceDoc(state.doc.lineAt(pos).from, pos);
  const inString = around?.t === 'str' && pos > around.from && (pos < around.to || !around.closed);
  // In a listing, the value is an element; in `x = List("…")` too.
  const element = t.list?.of || (p && model.container(p.type)?.of);
  const listName = t.list ? block.name : p && model.container(p.type) ? prop : null;

  if (inString) {
    const from = around.from + around.v.indexOf('"') + 1;
    const env = /env:(\w*)$/.exec(state.sliceDoc(from, pos));
    if (env) return { from: pos - env[1].length, options: (options.variables || []).map(v => value(v, { detail: 'stack variable' })), validFor: /^\w*$/ };
    if (statement[0]?.v === 'amends' || statement[0]?.v === 'import') return null;
    const names = namesIn(info);
    const pick = (list, detail) => ({ from, options: list.map((n, i) => value(n, { detail, boost: 20 - Math.min(i, 19) })), validFor: /^[\w.+/-]*$/ });
    // A mapping key with a fixed set of names.
    if (statement[0]?.v === '[' && t.map) {
      const keys = model.literals(t.map.key);
      return keys && pick(keys.filter(k => !block.set.has(k)), '');
    }
    const literal = model.literals(p && !model.container(p.type) ? p.type : element || '');
    if (literal) return { from, options: literal.map((l, i) => value(l, { detail: l === p?.def ? 'default' : '', boost: 20 - Math.min(i, 19) })), validFor: /^[\w.+-]*$/ };
    const named = prop && !listName ? namesFor(t.cls, prop) : listName ? namesFor(model.typeOf(block.parent || block, file).cls, listName) : null;
    return named ? pick(namesOf(names, named[0]), named[1]) : null;
  }

  const unit = /(\d[\d_.]*)\.(\w*)$/.exec(before);
  if (unit && p && UNITS[model.expand(p.type)]) {
    return { from: pos - unit[2].length, options: UNITS[model.expand(p.type)].map(([u, d], i) => value(u, { detail: d, boost: 9 - i })), validFor: /^\w*$/ };
  }

  const word = /[A-Za-z_]\w*$/.exec(before)?.[0] || '';
  const from = pos - word.length;
  const made = statement.findLast(x => x.t === 'id' && x.from < from);
  if (made?.v === 'new') {
    const type = element || p?.type;
    return { from, options: model.classesOf(type || '').map(c => blockOption(c, false)) };
  }
  if (equals >= 0) {
    if (!p || statement.length > equals + 2) return null;
    const expanded = model.expand(p.type);
    const literal = model.literals(p.type);
    if (literal) return { from, options: literal.map((l, i) => value(`"${l}"`, { detail: l === p.def ? 'default' : '', boost: 20 - Math.min(i, 19) })) };
    if (expanded === 'Boolean') return { from, options: ['true', 'false'].map(l => value(l, { detail: String(p.def) === l ? 'default' : '' })) };
    if (UNITS[expanded]) {
      const number = /(\d+)$/.exec(before)?.[1];
      if (number) return { from: pos - number.length, options: UNITS[expanded].map(([u, d], i) => value(`${number}.${u}`, { detail: d, boost: 9 - i })), validFor: /^\d+(\.\w*)?$/ };
      return { from, options: SAMPLES[expanded].map((s, i) => value(s, { boost: 9 - i })) };
    }
    const named = namesFor(t.cls, prop);
    if (named && !model.container(p.type)) return { from, options: namesOf(namesIn(info), named[0]).map(n => value(`"${n}"`, { detail: named[1] })) };
    const list = model.classesOf(p.type);
    return list.length ? { from, options: list.map(c => blockOption(c, true)) } : null;
  }

  if (!word && !context.explicit) return null;
  if (statement.some(x => x.from < from)) return null;
  const typed = word ? from : -1;
  const blocks = word ? (options.snippets || []).map(s => ({ label: s.name, type: 'text', detail: 'block', help: s.description, apply: s.body, section: { name: 'Blocks', rank: 3 } })) : [];
  const result = list => list.length ? { from, options: list, validFor: word ? /^[\w]*$/ : undefined } : null;

  if (t.cls === 'module') {
    // What the file's templates declare.
    if (options.template?.length) {
      const own = options.template.filter(s => !block.set.has(s.name) || block.set.get(s.name).keyTok.from === typed).map(s =>
        snippetOption(/^(String|ImageReference)\b/.test(s.type) ? `${s.name} = "\${}"` : `${s.name} = \${}`,
          { label: s.name, type: 'property', detail: s.type, help: s.doc, section: { name: 'Template', rank: 0 }, boost: 80 }));
      return result([...own, ...blocks]);
    }
    if (!state.doc.toString().trim() || !word && context.explicit && state.doc.length === 0) {
      return result(starts(options.schema).map(([label, detail, text], i) => snippetOption(text, { label, detail, type: 'class', boost: 9 - i })));
    }
    if (block.set.has('config')) return result(blocks);
    return result([snippetOption('config {\n\tname = "${my-stack}"\n\tengine = "${docker}"\n\tservices {\n\t\t${}\n\t}\n}', { label: 'config', type: 'property', detail: 'the stack' }), ...blocks]);
  }
  if (t.cls) return result([...settings(model, file, t.cls, block, typed, word), ...blocks]);
  if (t.list) return result([...model.classesOf(t.list.of).map(c => blockOption(c, true)), ...blocks]);
  if (t.map && ENTRY[t.name]) {
    const used = [...block.set.keys()];
    return result([snippetOption(ENTRY[t.name][0], { label: '["…"]', type: 'property', detail: ENTRY[t.name][1], help: used.length ? 'Already here: ' + used.join(', ') : '' }), ...blocks]);
  }
  return result(blocks);
}

// What usually comes next on an empty row.
export function nextStep(state, pos) {
  const file = state.field(fileOf);
  if (!state.doc.length) return [];
  const block = blockAt(read(state.doc), pos), t = model.typeOf(block, file);
  if (t.cls && t.cls !== 'module') {
    const inherits = block.partial || block.spread || (t.cls === 'DillConfig' && !file.whole);
    const needed = inherits ? [] : Object.entries(model.propsOf(t.cls)).filter(([, p]) => model.required(p)).map(([n]) => n);
    const known = (COMMON[t.cls] || []).filter(n => model.propOf(t.cls, n));
    return [...new Set([...needed, ...known])].filter(n => !block.set.has(n)).slice(0, 3);
  }
  if (t.list) return model.classesOf(t.list.of).map(c => 'new ' + c).slice(0, 2);
  return [];
}

// A computer has a pointer that hovers and a keyboard: there the list opens by
// itself after Enter. On touch it would cover the file, so only the faint line.
export const eagerHere = () => matchMedia('(hover: hover) and (pointer: fine)').matches;

const blankRow = state => !state.doc.lineAt(state.selection.main.head).text.trim();

function enter(view) {
  const { state } = view;
  if (!state.selection.main.empty || hasNextSnippetField(state)) return false;
  const left = !blankRow(state);
  if (completionStatus(state)) closeCompletion(view);
  if (!insertNewlineAndIndent(view)) return false;
  // Enter on a blank row is a blank line, and no list.
  if (left && eagerHere() && blankRow(view.state) && nextStep(view.state, view.state.selection.main.head).length) startCompletion(view);
  return true;
}

class NextStep extends WidgetType {
  constructor(text) { super(); this.text = text; }
  eq(other) { return other.text === this.text; }
  toDOM() {
    const el = document.createElement('span');
    el.className = 'ed-ghost';
    el.setAttribute('aria-hidden', 'true');
    el.textContent = this.text;
    if (eagerHere()) {
      const key = el.appendChild(document.createElement('kbd'));
      key.className = 'ui-kbd';
      key.textContent = suggestKey();
    }
    return el;
  }
}

// macOS often keeps Ctrl+Space for switching input sources.
export const isMac = () => /Mac|iPhone|iPad/.test(navigator.platform);
export const suggestKey = () => isMac() ? '⌥`' : 'Ctrl+Space';

// The faint line that says what usually comes next. It takes no keys.
const ghost = ViewPlugin.fromClass(class {
  constructor(view) { this.decorations = this.build(view); }
  update(update) { this.decorations = this.build(update.view); }
  build(view) {
    const { state } = view;
    if (!view.hasFocus || !blankRow(state) || completionStatus(state) || !state.selection.main.empty) return Decoration.none;
    const next = nextStep(state, state.selection.main.head);
    return next.length ? Decoration.set([Decoration.widget({ widget: new NextStep(next.join(', ') + '?'), side: 1 }).range(state.selection.main.head)]) : Decoration.none;
  }
}, { decorations: plugin => plugin.decorations });

// Typed text picks the first row. An empty row picks nothing, so that Enter
// stays a new line.
const preselect = EditorView.updateListener.of(update => {
  const { state, view } = update;
  if (completionStatus(state) !== 'active' || selectedCompletionIndex(state) !== null || blankRow(state)) return;
  queueMicrotask(() => {
    const now = view.state;
    if (completionStatus(now) === 'active' && selectedCompletionIndex(now) === null && !blankRow(now)) view.dispatch({ effects: setSelectedCompletion(0) });
  });
});

function helpLine(completion) {
  if (!completion.help) return null;
  const el = document.createElement('span');
  el.className = 'ed-opt-help';
  el.textContent = completion.help;
  return el;
}

export function suggestions(settingsFor) {
  return [
    config.of(settingsFor),
    autocompletion({
      override: [completionSource],
      icons: false,
      selectOnOpen: false,
      interactionDelay: 0,
      defaultKeymap: false,
      tooltipClass: state => blankRow(state) ? 'ed-list ed-next' : 'ed-list',
      addToOptions: [{ position: 90, render: helpLine }],
    }),
    ghost,
    preselect,
    listLook,
    Prec.high(keymap.of([{ key: 'Tab', run: acceptCompletion }, ...completionKeymap])),
    keymap.of([{ key: 'Enter', run: enter }]),
  ];
}
