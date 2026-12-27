// What can be written where the cursor is.
import { acceptCompletion, autocompletion, closeCompletion, completionKeymap, completionStatus, hasNextSnippetField, selectedCompletionIndex, setSelectedCompletion, snippet, startCompletion } from '@codemirror/autocomplete';
import { insertNewlineAndIndent } from '@codemirror/commands';
import { Facet, Prec, StateEffect, StateField } from '@codemirror/state';
import { Decoration, EditorView, keymap, ViewPlugin, WidgetType } from '@codemirror/view';
import { blockAt, read, tokenAt } from './scan.js';
import { namesIn, suits } from './model.js';
import { model, fileOf } from './state.js';
import { BLOCKS, COMMON, COMPOSE, ENTRY, HELPERS, PROPERTY, REFERS, starts, template, ROWS } from './words.js';
import { helpText } from './help-text.js';
import { listLook } from './look.js';

export const config = Facet.define({ combine: values => values[0] || {} });

const UNITS = {
  DataSize: [['mib', 'mebibytes'], ['gib', 'gibibytes'], ['kib', 'kibibytes']],
  Duration: [['s', 'seconds'], ['min', 'minutes'], ['ms', 'milliseconds'], ['h', 'hours']],
};
const SAMPLES = { DataSize: ['128.mib', '256.mib', '512.mib', '1.gib'], Duration: ['10.s', '30.s', '1.min', '5.min'] };

const NUMBERS = new Set(['Int', 'UInt', 'PosixId', 'Number']);
const namesOf = (names, kind) => kind === 'networks' ? ['default', ...names.networks] : names[kind];
// The section a block's entries are names of.
const refers = (model, block, file) => block.parent && block.kind === 'prop' ? REFERS[model.typeOf(block.parent, file).cls]?.[block.name] : undefined;
// The service a block is in, which cannot name itself.
function serviceOf(block, file) {
  let b = block;
  while (b.parent && !(file.fragment ? !b.parent.parent : b.parent.name === 'services' && b.parent.parent && !b.parent.parent.parent)) b = b.parent;
  return b.parent ? b.name : null;
}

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
  const [text, detail] = BLOCKS[cls] || ['new {\n\t${}\n}', ''];
  return snippetOption(prefix ? text : text.replace(/^new /, ''), { label: prefix ? 'new { … }' : cls, type: 'class', detail });
}

// How a setting starts, and whether there is then something to pick.
function setting(model, cls, name, p) {
  const kind = model.container(p.type);
  const expanded = model.expand(p.type);
  const words = model.choices(p.type);
  if (PROPERTY[name] && !model.literals(p.type)) return [PROPERTY[name], false];
  if (kind) {
    const free = kind.kind === 'list' && /^(Arg|String)$/.test(kind.of);
    return [`${name} {\n\t${free ? '"${}"' : '${}'}\n}`, !free];
  }
  if (model.literals(p.type)) return [`${name} = "\${}"`, true];
  const classes = model.classesOf(p.type).length;
  if (words.length || /^Boolean/.test(expanded) || classes > 1) return [`${name} = \${}`, true];
  if (classes === 1) return [`${name} {\n\t\${}\n}`, true];
  if (/String|Reference|Name|Path|Target|User|Hostname/.test(expanded)) return [`${name} = "\${}"`, !!REFERS[cls]?.[name]];
  return [`${name} = \${}`, false];
}

// The settings of a block that are not written yet.
function settings(model, file, cls, block, typed, word) {
  const common = COMMON[cls] || [], out = [];
  const written = name => block.set.has(name) && block.set.get(name).keyTok.from !== typed;
  const inherits = block.partial || block.spread || (cls === 'Recipe' && !file.whole);
  for (const [name, p] of Object.entries(model.propsOf(cls))) {
    if (p.fixed || written(name) || !suits(cls, block, name, inherits, typed)) continue;
    const required = !inherits && model.required(p), at = common.indexOf(name);
    const [text, then] = setting(model, cls, name, p);
    out.push(snippetOption(text, {
      label: name, type: 'property', detail: (required ? 'needed · ' : '') + model.label(p.type), help: helpText(p),
      section: required ? { name: 'Needed', rank: 0 } : at >= 0 ? { name: 'Common', rank: 1 } : { name: 'More', rank: 2 },
      boost: at >= 0 ? 60 - at * 3 : required ? 70 : 0,
    }, then));
  }
  if (cls === 'Service' && !written('healthcheck')) {
    out.push(snippetOption('healthcheck = false', { label: 'healthcheck = false', type: 'property', detail: 'turn the image’s check off', section: { name: 'More', rank: 2 } }));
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

// The calls of dill:helpers after its name, adding the import line when the
// file has none.
function helperOptions(model, file, p) {
  const number = p && NUMBERS.has(model.expand(p.type));
  return Object.entries(HELPERS).map(([name, text], i) => {
    const option = snippetOption(text(number ? '${0}' : '"${value}"'), { label: name, type: 'function', help: helpText({ doc: model.helpers[name] }), boost: 9 - i }, /\(/.test(text('')));
    if (file.helpers) return option;
    return {
      ...option,
      detail: 'adds the import',
      apply: (view, completion, from, to) => {
        const head = view.state.doc.sliceString(0, 8000);
        const last = [...head.matchAll(/^[ \t]*(?:amends|extends|import)[ \t]+"[^"\n]*".*$/gm)].at(-1);
        const at = last ? last.index + last[0].length : 0;
        const line = 'import "dill:helpers" as dill';
        const insert = last ? '\n' + line : line + '\n';
        view.dispatch({ changes: { from: at, insert }, userEvent: 'input.complete' });
        option.apply(view, completion, from + insert.length, to + insert.length);
      },
    };
  });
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
  // `["name"] = …`, an entry of a mapping.
  const entryValue = t.map && equals >= 0 && statement[0].v === '[' ? t.map.of : null;
  const before = state.sliceDoc(state.doc.lineAt(pos).from, pos);
  const inString = around?.t === 'str' && pos > around.from && (pos < around.to || !around.closed);
  const listed = refers(model, block, file);
  const named = kind => {
    const self = kind === 'services' ? serviceOf(block, file) : null;
    return namesOf(namesIn(info), kind).filter(n => n !== self);
  };
  const detailOf = kind => `${kind === 'networks' || kind === 'volumes' || kind === 'secrets' ? 'declared ' + kind.slice(0, -1) : kind.slice(0, -1) + ' in this file'}`;
  const variables = (from, prefix) => ({ from, options: (options.variables || []).map(v => value(prefix + v, { detail: 'stack variable' })), validFor: /^\w*$/ });

  if (inString) {
    const from = around.from + around.v.indexOf('"') + 1;
    const written = state.sliceDoc(state.doc.lineAt(pos).from, from);
    if (/\b(?:variable|required|optional)\(\s*"$/.test(written)) return variables(from, '');
    const env = /env:(\w*)$/.exec(state.sliceDoc(from, pos));
    if (env) return variables(pos - env[1].length, 'DILL_VAR_');
    if (statement[0]?.v === 'amends' || statement[0]?.v === 'import') return null;
    const pick = (list, detail) => ({ from, options: list.map((n, i) => value(n, { detail, boost: 20 - Math.min(i, 19) })), validFor: /^[\w.+/-]*$/ });
    // The name of an entry.
    if (statement[0]?.v === '[' && equals < 0 && t.map) {
      const keys = model.literals(t.map.key) || (listed && named(listed));
      return keys ? pick(keys.filter(k => !block.set.has(k)), listed ? detailOf(listed) : '') : null;
    }
    const type = entryValue || (p ? p.type : t.list?.of) || '';
    const words = model.choices(type);
    if (words.length) return { from, options: words.map((l, i) => value(l, { detail: l === p?.def ? 'default' : '', boost: 20 - Math.min(i, 19) })), validFor: /^[\w.+-]*$/ };
    const kind = prop ? REFERS[t.cls]?.[prop] : t.list ? listed : null;
    return kind ? pick(named(kind), detailOf(kind)) : null;
  }

  // What follows the name of dill:helpers.
  const called = /(?<![\w.])([A-Za-z_]\w*)\.(\w*)$/.exec(before);
  if (called && called[1] === (file.helpers || (!file.aliases.has('dill') && !file.fragment && 'dill'))) {
    return { from: pos - called[2].length, options: helperOptions(model, file, p), validFor: /^\w*$/ };
  }

  const unit = /(\d[\d_]*)\.(\w*)$/.exec(before);
  if (unit && p && UNITS[model.expand(p.type)]) {
    return { from: pos - unit[2].length, options: UNITS[model.expand(p.type)].map(([u, d], i) => value(u, { detail: d, boost: 9 - i })), validFor: /^\w*$/ };
  }

  const word = /[A-Za-z_]\w*$/.exec(before)?.[0] || '';
  const from = pos - word.length;
  const made = statement.findLast(x => x.t === 'id' && x.from < from);
  if (made?.v === 'new') {
    const type = entryValue || p?.type || t.list?.of;
    return { from, options: model.classesOf(type || '').map(c => blockOption(c, false)) };
  }
  if (equals >= 0) {
    if (statement.length > equals + 2) return null;
    if (entryValue) {
      const [cls] = model.classesOf(entryValue);
      return cls ? { from, options: blockRows(cls, statement[equals - 1], named) } : null;
    }
    if (!p) return null;
    const expanded = model.expand(p.type);
    if (UNITS[expanded]) {
      const number = /(\d+)$/.exec(before)?.[1];
      if (number) return { from: pos - number.length, options: UNITS[expanded].map(([u, d], i) => value(`${number}.${u}`, { detail: d, boost: 9 - i })), validFor: /^\d+(\.\w*)?$/ };
      return { from, options: SAMPLES[expanded].map((s, i) => value(s, { boost: 9 - i })) };
    }
    const kind = REFERS[t.cls]?.[prop];
    if (kind && !model.container(p.type)) return { from, options: named(kind).map(n => value(`"${n}"`, { detail: detailOf(kind) })) };
    const out = model.choices(p.type).map((l, i) => value(`"${l}"`, { detail: l === p.def ? 'default' : '', boost: 20 - Math.min(i, 19) }));
    if (expanded === 'Boolean') out.push(...['true', 'false'].map(l => value(l, { detail: String(p.def) === l ? 'default' : '' })));
    else if (/\bBoolean\b/.test(expanded)) out.push(value('false', { detail: 'off' }));
    const [cls] = model.classesOf(p.type);
    if (cls) out.push(...blockRows(cls, statement[0], named));
    return out.length ? { from, options: out } : null;
  }

  if (!word && !context.explicit) return null;
  if (statement.some(x => x.from < from)) return null;
  const typed = word ? from : -1;
  const blocks = word ? (options.snippets || []).map(s => ({ label: s.name, type: 'text', detail: 'block', help: s.description, apply: s.body, section: { name: 'Blocks', rank: 3 } })) : [];
  const result = list => list.length ? { from, options: list, validFor: word ? /^[\w]*$/ : undefined } : null;

  if (!block.parent && !file.fragment && !state.doc.toString().trim()) {
    return result(starts(options.schema).map(([label, detail, text], i) => snippetOption(text, { label, detail, type: 'class', boost: 9 - i })));
  }
  // What the file's templates declare, at its top.
  const own = block.parent || file.fragment ? [] : (options.template || []).filter(s => !block.set.has(s.name) || block.set.get(s.name).keyTok.from === typed).map(s =>
    snippetOption(/^(String|ImageReference)\b/.test(s.type) ? `${s.name} = "\${}"` : `${s.name} = \${}`,
      { label: s.name, type: 'property', detail: s.type, help: s.doc, section: { name: 'Template', rank: 0 }, boost: 80 }));
  if (t.cls) return result([...own, ...settings(model, file, t.cls, block, typed, word), ...blocks]);
  if (t.list) {
    const written = new Set(block.items.map(i => i.value?.[0]?.value));
    const words = listed ? named(listed) : model.choices(t.list.of);
    const rows = words.filter(w => !written.has(w)).map(w => value(`"${w}"`, { detail: listed ? detailOf(listed) : '' }));
    if (block.name === 'secrets' && !listed) rows.push(snippetOption('"${db-password}"', { label: '"…"', type: 'property', detail: 'a secret' }));
    return result([...rows, ...model.classesOf(t.list.of).map(c => blockOption(c, true)), ...blocks]);
  }
  if (t.map) {
    const used = [...block.set.keys()];
    const free = (listed ? named(listed) : []).filter(n => !block.set.has(n));
    const keys = model.literals(t.map.key);
    let rows = free.map((n, i) => snippetOption(`["${n}"] {}`, { label: `["${n}"]`, type: 'property', detail: detailOf(listed), boost: 20 - Math.min(i, 19) }));
    if (keys) rows = keys.filter(k => !block.set.has(k)).map(k => snippetOption(`["${k}"] = \${}`, { label: `["${k}"]`, type: 'property', detail: '' }));
    else if (!rows.length) {
      rows = (ENTRY[t.name] || []).map(([label, text, note], i) => snippetOption(text, { label, type: 'property', detail: note, help: used.length ? 'Already here: ' + used.join(', ') : '', boost: 9 - i }));
    }
    return result([...rows, ...blocks]);
  }
  return result(blocks);
}

// A block in place of `name = `: Pkl writes it without the sign.
function blockRows(cls, name, named) {
  const at = (label, text, detail) => {
    const apply = snippet(template(text));
    return { label, type: 'class', detail, apply: (view, completion, from, to) => apply(view, completion, name.to, to) };
  };
  if (cls === 'ServiceNetwork') {
    const others = named('services');
    if (others.length) return others.map(s => at(`{ service = "${s}" }`, ` { service = "${s}" }`, 'share its network'));
    return [at('{ service = "…" }', ' { service = "${db}" }', 'share a service’s network')];
  }
  if (ROWS[cls]) return ROWS[cls].map(row => at(...row));
  const text = PROPERTY[name.v]?.slice(name.v.length) || ' {\n\t${}\n}';
  return [at('{ … }', text, 'a block')];
}

// What usually comes next on an empty row.
export function nextStep(state, pos) {
  const file = state.field(fileOf);
  if (!state.doc.length) return [];
  const block = blockAt(read(state.doc), pos), t = model.typeOf(block, file);
  if (t.cls && (t.cls !== 'Recipe' || file.stack)) {
    const inherits = block.partial || block.spread || (t.cls === 'Recipe' && !file.whole);
    const needed = inherits ? [] : Object.entries(model.propsOf(t.cls)).filter(([, p]) => model.required(p)).map(([n]) => n);
    const known = (COMMON[t.cls] || []).filter(n => model.propOf(t.cls, n));
    return [...new Set([...needed, ...known])].filter(n => !block.set.has(n) && suits(t.cls, block, n, inherits)).slice(0, 3);
  }
  if (t.list) return model.classesOf(t.list.of).length ? ['new { … }'] : [];
  if (t.map) {
    const kind = refers(model, block, file);
    const free = kind ? namesOf(namesIn(read(state.doc)), kind).filter(n => !block.set.has(n) && n !== serviceOf(block, file)) : [];
    if (free.length) return free.slice(0, 3).map(n => `["${n}"]`);
    return ENTRY[t.name] ? ['["…"]'] : [];
  }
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
