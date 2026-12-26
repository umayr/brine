// What the schema says about a place in a file.
const amends = /^\s*amends\s+"([^"]*)"/m;
const imported = /^\s*import\s+"(?:[^"]*dill\.pkl|dill:schema(?:@[^"]*)?)"(?:\s+as\s+([A-Za-z_]\w*))?/gm;

const bare = t => (t || '').replace(/\?$/, '');

// What the file is built on. A file that amends another file gets settings and
// names from it, so nothing written there can be called missing. A foreign one is
// built on a schema that may not be Dill's, so none of its names is called unknown.
export function baseOf(text) {
  const base = amends.exec(text)?.[1];
  const aliases = new Set([...text.matchAll(imported)].map(m => m[1] || 'dill'));
  const foreign = /^(package:|https:|@).*dill\.pkl$/.test(base) && !base.startsWith('package://pkg.ushd.ca/dill@');
  return { base, stack: !!base, foreign, whole: !!base && /(^|\/)dill\.pkl$|^dill:schema(@|$)/.test(base), aliases };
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
      if (!(to.includes('|') || to.startsWith('"') || has(classes, to) || has(aliases, to))) break;
      t = bare(to);
    }
    // A list that takes either form is offered as the shorter one.
    return t.replace(/^Listing<(.+)>\|List<\1>$/, 'List<$1>');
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
  const classesOf = type => expand(type).split('|').map(bare).filter(c => has(classes, c));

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
    if (!block.parent) return file.fragment ? { map: { kind: 'map', of: 'Service' }, name: 'services' } : { cls: 'module' };
    const up = typeOf(block.parent, file);
    if (block.kind === 'same') return up;
    // A block of a class from another module is not Dill's.
    const made = block.type && (!block.module || file.aliases.has(block.module)) && has(classes, block.type) ? block.type : null;
    let type = null;
    if (up.cls === 'module') type = block.name === 'config' ? 'DillConfig' : null;
    else if (up.cls && block.kind === 'prop') type = propOf(up.cls, block.name)?.type;
    else if (up.map && block.kind === 'entry') type = up.map.of;
    else if (up.map && block.name === 'default') type = up.map.of;
    else if (up.list && block.kind === 'element') type = up.list.of;
    const result = ofType(type, made);
    if (!type && made && block.kind === 'element') return { cls: made, union: [made], type: made };
    if (block.type && !made && !['Listing', 'Mapping', 'Dynamic'].includes(block.type)) return {};
    if (result.map) result.name = block.name;
    return result;
  }

  // Needed: no default, and not allowed to be left out.
  const required = p => !p.fixed && !p.type.endsWith('?') && p.def === undefined && !/^(Listing|Mapping)</.test(p.type) && p.type !== 'LifecycleHooks';

  function label(type) {
    const lit = literals(type);
    if (lit) return lit.length > 4 ? `one of ${lit.length}` : lit.join(' · ');
    const c = container(type);
    if (c) return c.kind === 'map' ? 'names and values' : 'list';
    const e = expand(type);
    const words = { String: 'text', Int: 'number', Number: 'number', UInt: 'number', Boolean: 'true or false', DataSize: 'size', Duration: 'time', ResourceName: 'name', EngineName: 'name', SecretName: 'name', EnvName: 'name', ImageReference: 'image', AbsolutePath: 'path', MountTarget: 'path', SecretTarget: 'path', ProcessUser: 'user', Hostname: 'host name', PosixId: 'number' };
    return words[e] || (classesOf(type).length ? 'block' : 'text');
  }

  return { classes, has: cls => has(classes, cls), propsOf, propOf, expand, literals, container, classesOf, typeOf, required, label };
}

// Names written in the file itself.
export function namesIn(info) {
  const names = { services: [], volumes: [], jobs: [], networks: [], secrets: [] };
  const open = new Set(); // sections whose names cannot all be read
  const config = info.root.set.get('config');
  const section = info.blocks.filter(b => b.parent === config?.block && b.kind === 'prop');
  for (const b of section) {
    if (['services', 'volumes', 'jobs'].includes(b.name)) names[b.name].push(...[...b.set.keys()].filter(k => k !== 'default'));
    if (['networks', 'secrets'].includes(b.name)) {
      for (const item of b.items) {
        const v = item.block?.set.get('name')?.value;
        if (v?.length === 1 && v[0].t === 'str' && !v[0].computed) names[b.name].push(v[0].value);
        else open.add(b.name);
      }
    }
    if (b.partial || b.spread) open.add(b.name);
  }
  // A section set to a value of its own, such as a local, is not readable.
  for (const [name, entry] of config?.block?.set || []) if (name in names && !entry.block) open.add(name);
  if (!config?.block || config.block.partial || config.block.spread) Object.keys(names).forEach(n => open.add(n));
  return { ...names, open };
}
