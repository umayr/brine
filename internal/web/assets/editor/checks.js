// The quick checks, made in the browser. Only what can be said without doubt;
// Dill decides the rest.
import { namesIn } from './model.js';
import { COMPOSE, KINDS, REFERS } from './words.js';

// Edits between two words, a swap of neighbours counting as one.
function distance(a, b) {
  const d = Array.from({ length: a.length + 1 }, (_, i) => [i]);
  for (let j = 1; j <= b.length; j++) d[0][j] = j;
  for (let i = 1; i <= a.length; i++) {
    for (let j = 1; j <= b.length; j++) {
      d[i][j] = Math.min(d[i - 1][j] + 1, d[i][j - 1] + 1, d[i - 1][j - 1] + (a[i - 1] === b[j - 1] ? 0 : 1));
      if (i > 1 && j > 1 && a[i - 1] === b[j - 2] && a[i - 2] === b[j - 1]) d[i][j] = Math.min(d[i][j], d[i - 2][j - 2] + 1);
    }
  }
  return d[a.length][b.length];
}
const closest = (word, list) => list.map(w => [distance(word.toLowerCase(), w.toLowerCase()), w]).sort((a, b) => a[0] - b[0]).find(([d]) => d <= 2 && d < word.length)?.[1];

const NUMBERS = new Set(['Int', 'UInt', 'PosixId', 'Number']);
const UNITS = { DataSize: { b: 'b', k: 'kib', kb: 'kib', m: 'mib', mb: 'mib', g: 'gib', gb: 'gib', '': 'mib' }, Duration: { ms: 'ms', s: 's', m: 'min', min: 'min', h: 'h', '': 's' } };
const SAMPLE_UNIT = { DataSize: 'mib', Duration: 's' };

export function check(text, info, model, file) {
  const out = [];
  // A file that is not built on anything is not a stack.
  if (!file.stack && !file.fragment) return out;
  const names = namesIn(info);
  // What is not written here may come from elsewhere: a base, a loop.
  const complete = file.whole && !info.generated && !info.unbalanced;
  const lineAt = pos => text.slice(0, pos).split('\n').length;
  const indentAt = pos => /^[ \t]*/.exec(text.slice(text.lastIndexOf('\n', pos) + 1, pos + 1))[0];
  const fix = (title, from, to, insert, cursor) => ({ title, from, to, insert, cursor });
  const add = (from, to, message, how) => out.push({ from, to, message, fix: how || null });

  const insertIn = (block, line, title) => {
    const indent = indentAt(block.from) + '  ';
    const rest = text.slice(block.from + 1);
    // What stood on the same line stays apart from what is put before it.
    const closing = rest[0] === '}' ? '\n' + indentAt(block.from) : /^[ \t]*[^ \t\r\n]/.test(rest) ? ';' : '';
    return fix(title, block.from + 1, block.from + 1, `\n${indent}${line.replaceAll('\n', '\n' + indent)}${closing}`);
  };
  const declare = (section, name) => {
    const line = section === 'secrets' ? `"${name}"` : `["${name}"] {}`;
    const entry = info.root.set.get(section);
    if (entry?.block) return insertIn(entry.block, line, `Declare ${name}`);
    if (entry) return null;
    const end = text.trimEnd().length;
    return fix(`Declare ${name}`, end, text.length, `\n\n${section} {\n  ${line}\n}\n`);
  };
  // A name of something the recipe has to declare, written at v.
  const named = (section, v) => {
    // An empty name is one still to be written.
    if (!complete || v?.t !== 'str' || !v.closed || v.computed || !v.value || names.open.has(section)) return;
    if (names[section].includes(v.value) || (section === 'networks' && v.value === 'default')) return;
    if (section === 'services' || section === 'jobs') {
      const near = closest(v.value, names[section]);
      add(v.from, v.to, `There is no ${section.slice(0, -1)} “${v.value}” in this file.`, near && fix(`Change to "${near}"`, v.from, v.to, `"${near}"`));
    } else {
      const what = section[0].toUpperCase() + section.slice(1, -1);
      add(v.from, v.to, `${what} “${v.value}” is not declared.`, declare(section, v.value));
    }
  };

  // What stands in the recipe: its own sections, or a building block's entries.
  const inStack = block => {
    let b = block;
    while (b.parent?.parent) b = b.parent;
    return !b.parent || (file.fragment ? b.kind === 'entry' : b.kind === 'prop' && !!model.propOf('Recipe', b.name));
  };
  const types = new Map();
  const ports = new Map();
  for (const block of info.blocks) {
    const t = model.typeOf(block, file);
    types.set(block, t);
    if (!inStack(block)) continue;

    const section = block.kind === 'prop' && REFERS[types.get(block.parent)?.cls]?.[block.name];
    if (section) {
      for (const { keyTok, block: own } of block.set.values()) {
        if (own?.set.get('required')?.value?.[0]?.v !== 'false') named(section, keyTok);
      }
      for (const { value } of block.items) if (value?.length === 1) named(section, value[0]);
    }

    if (!t.cls || (t.cls === 'Recipe' && !file.whole)) continue;
    const props = model.propsOf(t.cls);
    for (const [name, { keyTok, value }] of block.set) {
      const p = model.propOf(t.cls, name);
      if (!p) {
        if (file.foreign || keyTok.t !== 'id' || (t.cls === 'Recipe' && name === 'output')) continue;
        const theirs = COMPOSE[t.cls]?.[name]?.[0];
        const near = theirs || closest(name, Object.keys(props));
        add(keyTok.from, keyTok.to, theirs ? `Compose's ${name} is ${theirs} here.` : `${t.cls === 'Recipe' ? 'A recipe' : t.cls} has no “${name}”.${near ? ` Did you mean ${near}?` : ''}`, near && fix(`Change to ${near}`, keyTok.from, keyTok.to, near));
        continue;
      }
      // Only a value written out, not one that is worked out.
      if (value?.length !== 1) continue;
      const v = value[0];
      if (v.t === 'str' && (!v.closed || v.computed)) continue;
      const e = model.expand(p.type), literals = model.textChoices(p.type);
      if (literals && v.t === 'str' && !file.foreign && !literals.includes(v.value)) {
        const near = closest(v.value, literals);
        const some = literals.length > 6 ? '' : ` Use ${literals.join(', ')}.`;
        add(v.from, v.to, `“${v.value}” is not a ${name} value.${some}`, near && fix(`Change to "${near}"`, v.from, v.to, `"${near}"`));
      } else if (UNITS[e] && v.t === 'num' && !v.unit) {
        add(v.from, v.to, `${name} needs a unit, such as ${v.v}.${SAMPLE_UNIT[e]}.`, fix(`Add .${SAMPLE_UNIT[e]}`, v.to, v.to, '.' + SAMPLE_UNIT[e]));
      } else if (UNITS[e] && v.t === 'str') {
        const m = /^(\d+(?:\.\d+)?)\s*([a-z]*)$/i.exec(v.value);
        const unit = m && UNITS[e][m[2].toLowerCase()];
        add(v.from, v.to, `${name} is written without quotes, with a unit.`, unit && fix(`Change to ${m[1]}.${unit}`, v.from, v.to, `${m[1]}.${unit}`));
      } else if (NUMBERS.has(e) && v.t === 'str' && /^\d+$/.test(v.value)) {
        add(v.from, v.to, `${name} is a number. Remove the quotes.`, fix('Remove the quotes', v.from, v.to, v.value));
      } else if (v.t === 'str' && REFERS[t.cls]?.[name]) {
        named(REFERS[t.cls][name], v);
      }
    }

    // A needed setting, in a block that starts empty and is written here whole.
    const parent = types.get(block.parent);
    const defaulted = parent?.map && block.parent.blocksDefault;
    if (complete && !file.fragment && block.closed && !block.partial && !block.spread && !defaulted && block.name !== 'default') {
      // A mount needs one of the settings that say its kind, a volume as a rule.
      const unsaid = t.cls === 'Mount' && !Object.keys(KINDS).some(n => block.set.has(n));
      const missing = unsaid ? ['volume'] : Object.entries(props).filter(([n, p]) => model.required(p) && !block.set.has(n)).map(([n]) => n);
      if (missing.length) {
        const head = block.head[0] || { from: block.from };
        const what = t.cls === 'Service' && block.name ? `Service “${block.name}”` : t.cls;
        const first = missing[0], type = props[first].type;
        const words = model.textChoices(type);
        const quoted = /String|Reference|Name|Path|Target|User|Hostname/.test(model.expand(type));
        // The line, and how far before its end the cursor goes.
        const [line, back] = model.container(type) ? [`${first} { "" }`, 3]
          : model.classesOf(type).length ? [`${first} {}`, 1]
          : words ? [`${first} = "${words[0]}"`, 0]
          : quoted ? [`${first} = ""`, 1] : [`${first} = `, 0];
        const how = insertIn(block, line, `Add ${first}`);
        how.cursor = how.insert.indexOf(line) + line.length - back;
        add(head.from, block.from + 1, unsaid ? 'A mount needs volume, bind or tmpfs = true.' : `${what} needs ${missing.join(' and ')}.`, how);
      }
    }

    if (t.cls === 'Port' && !info.generated) {
      const number = name => { const v = block.set.get(name)?.value; return v?.length === 1 ? v[0] : null; };
      const published = number('published');
      if (published?.t === 'num' && Number(published.v) !== 0) {
        const key = [Number(published.v), number('protocol')?.value || 'tcp', number('hostIp')?.value || ''].join('/');
        if (ports.has(key)) {
          let free = Number(published.v) + 1;
          while (ports.has([free, ...key.split('/').slice(1)].join('/'))) free++;
          add(published.from, published.to, `Host port ${published.v} is already used on line ${lineAt(ports.get(key))}.`, fix(`Use ${free}`, published.from, published.to, String(free)));
        } else ports.set(key, published.from);
      }
    }
  }
  return out.sort((a, b) => a.from - b.from);
}
