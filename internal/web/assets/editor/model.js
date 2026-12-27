// What the schema says about a place in a file.
import { KINDS } from './words.js';
const based = /^\s*(amends|extends)\s+"([^"]*)"/m;
const imported = /^\s*import\s+"(?:[^"]*dill\.pkl|dill:schema(?:@[^"]*)?)"(?:\s+as\s+([A-Za-z_]\w*))?/gm;
const helping = /^\s*import\s+"(?:[^"]*helpers\.pkl|dill:helpers(?:@[^"]*)?)"(?:\s+as\s+([A-Za-z_]\w*))?/m;

const bare = t => (t || '').replace(/\?$/, '');

// What the file is built on. A file that amends another file gets settings and
// names from it, so nothing written there can be called missing. A foreign one is
// built on a schema that may not be Dill's, so none of its names is called unknown.
// helpers is the name dill:helpers is imported under, if it is.
export function baseOf(text) {
  const [, how, base] = based.exec(text) || [];
  const aliases = new Set([...text.matchAll(imported)].map(m => m[1] || 'dill'));
  const helpers = helping.exec(text);
  const foreign = /^(package:|https:|@).*dill\.pkl$/.test(base) && !base.startsWith('package://pkg.ushd.ca/dill@');
  return { base, stack: !!base, foreign, whole: how === 'amends' && /(^|\/)dill\.pkl$|^dill:schema(@|$)/.test(base), aliases, helpers: helpers && (helpers[1] || 'helpers') };
}

export function createModel(data) {
  const classes = data.classes || {}, aliases = data.aliases || {};
  const has = (object, key) => Object.prototype.hasOwnProperty.call(object, key);
  const propsOf = cls => has(classes, cls) ? classes[cls].props : {};
  const propOf = (cls, name) => has(propsOf(cls), name) ? propsOf(cls)[name] : null;

  // An alias is followed when it stands for a choice or a block; a kind of
  // text keeps its name, which says more.
  function expand(type) {
    let t = bare(type);
    while (has(aliases, t)) {
      const to = aliases[t];
      if (!(to.includes('|') || to.startsWith('"') || /^(Listing|List|Mapping)</.test(to) || has(classes, to) || has(aliases, to))) break;
      t = bare(to);
    }
    return t;
  }
  function literals(type) {
    const e = expand(type);
    if (!e || e.includes('<')) return null;
    const out = [];
    for (const part of e.split('|')) {
      if (part.startsWith('"')) out.push(part.slice(1, -1));
      else if (part !== e && has(aliases, part)) { const inner = literals(part); if (!inner) return null; out.push(...inner); }
      else return null;
    }
    return out;
  }
  function container(type) {
    const m = /^(Listing|List|Mapping)<(.*)>$/.exec(expand(type));
    if (!m) return null;
    if (m[1] !== 'Mapping') return { kind: 'list', of: m[2] };
    const i = m[2].indexOf(',');
    return { kind: 'map', key: m[2].slice(0, i), of: m[2].slice(i + 1) };
  }
  // The forms a value can take, apart from a mapping or a listing as a whole.
  const forms = type => (container(type) ? [] : expand(type).split('|').map(bare));
  const classesOf = type => forms(type).filter(c => has(classes, c));
  const quoted = form => (form.startsWith('"') ? [form.slice(1, -1)] : (has(aliases, form) && literals(form)) || []);
  // The words a value can be, among other forms.
  const choices = type => forms(type).flatMap(quoted);
  // The only texts a value can be, or null when other text goes too.
  function textChoices(type) {
    const other = form => has(classes, form) || /^(Int|Boolean|Listing<.*>)$/.test(form);
    const words = choices(type);
    return words.length && forms(type).every(f => quoted(f).length || other(f)) ? words : null;
  }

  function ofType(type, made) {
    if (!type) return {};
    const c = container(type);
    if (c) return c.kind === 'map' ? { map: c, type } : { list: c, type };
    const union = classesOf(type);
    const cls = made && union.includes(made) ? made : union.length === 1 ? union[0] : null;
    return { cls, union, type };
  }

  // What a block is: a class with settings, a mapping or a listing.
  function typeOf(block, file) {
    if (!block.parent) return file.fragment ? { map: { kind: 'map', of: 'Service' }, name: 'services' } : { cls: 'Recipe' };
    const up = typeOf(block.parent, file);
    if (block.kind === 'same') return up;
    // A block of a class from another module is not Dill's.
    const made = block.type && (!block.module || file.aliases.has(block.module)) && has(classes, block.type) ? block.type : null;
    let type = null;
    if (up.cls && block.kind === 'prop') type = propOf(up.cls, block.name)?.type;
    else if (up.map && block.kind === 'entry') type = up.map.of;
    else if (up.map && block.name === 'default') type = up.map.of;
    else if (up.list && block.kind === 'element') type = up.list.of;
    const result = ofType(type, made);
    if (!type && made && block.kind === 'element') return { cls: made, union: [made], type: made };
    if (block.type && !made && !['Listing', 'Mapping', 'Dynamic'].includes(block.type)) return {};
    if (result.map) result.name = block.name;
    return result;
  }

  // Needed: no default, and not allowed to be left out. The path of a secret is
  // given to it by the container it is mounted in.
  const required = p => !p.fixed && !p.type.endsWith('?') && p.def === undefined && !/^(Listing|Mapping)</.test(p.type) && !['LifecycleHooks', 'SecretTarget'].includes(p.type);

  function label(type) {
    const lit = literals(type);
    if (lit) return lit.length > 4 ? `one of ${lit.length}` : lit.join(' · ');
    if (choices(type).length && classesOf(type).length) return choices(type).join(' · ');
    const c = container(type);
    if (c) return c.kind === 'map' ? 'names and values' : 'list';
    const e = expand(type);
    const words = { String: 'text', Int: 'number', Number: 'number', UInt: 'number', Boolean: 'true or false', DataSize: 'size', Duration: 'time', ResourceName: 'name', EngineName: 'name', SecretName: 'name', EnvName: 'name', ImageReference: 'image', AbsolutePath: 'path', MountTarget: 'path', SecretTarget: 'path', ProcessUser: 'user', Hostname: 'host name', PosixId: 'number' };
    return words[e] || (classesOf(type).length ? 'block' : 'text');
  }

  return { classes, helpers: data.helpers || {}, has: cls => has(classes, cls), propsOf, propOf, expand, literals, choices, textChoices, container, classesOf, typeOf, required, label };
}

// Which kind of mount a block says it is, apart from the word being typed.
export function mountKind(block, typed) {
  return Object.keys(KINDS).find(name => {
    const entry = block.set.get(name), said = entry?.value?.[0]?.v;
    return entry && entry.keyTok.from !== typed && said !== 'null' && !(name === 'tmpfs' && said === 'false');
  });
}

// Whether a setting goes in a block. In a mount that depends on its kind; one
// that gets settings from elsewhere and says no kind may be of any.
export function suits(cls, block, name, inherits, typed) {
  if (cls !== 'Mount') return true;
  const kind = mountKind(block, typed);
  if (kind) return KINDS[kind].includes(name) || name === kind;
  return inherits || name in KINDS || name === 'readOnly';
}

// Names written in the file itself.
export function namesIn(info) {
  const names = { services: [], volumes: [], jobs: [], networks: [], secrets: [] };
  const open = new Set(); // sections whose names cannot all be read
  for (const b of info.blocks) {
    if (b.parent !== info.root || b.kind !== 'prop' || !(b.name in names)) continue;
    if (b.name === 'secrets') {
      for (const { value } of b.items) {
        if (value.length === 1 && value[0].t === 'str' && !value[0].computed) names.secrets.push(value[0].value);
        else open.add(b.name);
      }
    } else names[b.name].push(...[...b.set].filter(([, e]) => e.keyTok.t === 'str').map(([k]) => k));
    if (b.partial || b.spread) open.add(b.name);
  }
  // A section set to a value of its own, such as a local, is not readable.
  for (const [name, entry] of info.root.set) if (name in names && !entry.block) open.add(name);
  return { ...names, open };
}
