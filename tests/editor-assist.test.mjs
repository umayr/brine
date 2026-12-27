// The suggestions, without a browser: what is offered at a marked place.
import test from 'node:test';
import assert from 'node:assert/strict';
import { CompletionContext } from '@codemirror/autocomplete';
import { EditorState } from '@codemirror/state';
import data from '../internal/editorschema/schema.json' with { type: 'json' };
import { completionSource, config, nextStep } from '../internal/web/assets/editor/complete.js';
import { helpAt } from '../internal/web/assets/editor/help.js';
import { baseOf, createModel } from '../internal/web/assets/editor/model.js';
import { check } from '../internal/web/assets/editor/checks.js';
import { scan } from '../internal/web/assets/editor/scan.js';
import { fileOf, fragment } from '../internal/web/assets/editor/state.js';
import { BLOCKS, COMMON, COMPOSE, ENTRY, HELPERS, KINDS, PROPERTY, REFERS, ROWS, starts, template } from '../internal/web/assets/editor/words.js';

const schema = 'dill:schema@0.45.0';
const head = `amends "${schema}"\n\n`;

// `|` marks the cursor.
function at(marked, { explicit = false, isFragment = false, variables = [] } = {}) {
  const pos = marked.indexOf('|');
  assert.ok(pos >= 0, 'no cursor');
  const state = EditorState.create({ doc: marked.replace('|', ''), extensions: [fileOf, fragment.of(isFragment), config.of({ schema, variables, snippets: [] })] });
  return { state, pos, result: completionSource(new CompletionContext(state, pos, explicit)) };
}
const labels = (marked, options) => at(marked, options).result?.options.map(o => o.label) ?? [];
const inService = body => `${head}volumes {\n  ["data"] {}\n}\nsecrets { "api-key" }\nnetworks { ["back"] {} }\njobs { ["migrate"] { image = "x"; command { "true" } } }\nservices {\n  ["db"] {\n    image = "postgres"\n  }\n  ["web"] {\n    ${body}\n  }\n}\n`;

// What a row leaves behind, with the fields of its template filled by their text.
function chosen(marked, label, options) {
  const { state, pos, result } = at(marked, options);
  const row = result.options.find(o => o.label === label);
  assert.ok(row, `no ${label} in ${result.options.map(o => o.label)}`);
  let now = state;
  const view = { get state() { return now; }, dispatch(...specs) { const tr = specs[0].state ? specs[0] : now.update(...specs); now = tr.state; } };
  if (typeof row.apply === 'function') row.apply(view, row, result.from, pos);
  else view.dispatch({ changes: { from: result.from, to: pos, insert: row.apply || row.label } });
  return now.doc.toString();
}

test('a service offers what is not set, needed and common first', () => {
  const { result } = at(inService('|'), { explicit: true });
  const byLabel = Object.fromEntries(result.options.map(o => [o.label, o]));
  assert.equal(byLabel.image.section.name, 'Needed', 'inherited settings are there');
  assert.equal(byLabel.ports.section.name, 'Common');
  assert.equal(byLabel.sysctls.section.name, 'More');
  assert.ok(byLabel.image.help, 'each row has its line of help');
  assert.ok(byLabel['healthcheck = false']);
  assert.ok(!labels(inService('image = "nginx"\n    |'), { explicit: true }).includes('image'));
});

test('the settings of the recipe are offered where it begins', () => {
  const found = labels(`${head}|`, { explicit: true });
  for (const name of ['name', 'engine', 'services', 'volumes', 'networks', 'secrets', 'jobs']) assert.ok(found.includes(name), name);
  assert.ok(!found.includes('config') && !found.includes('output'));
});

test('an empty row takes no suggestions on its own', () => {
  assert.equal(at(inService('|')).result, null);
});

test('values, units and blocks', () => {
  assert.deepEqual(labels(inService('restart = |')), ['"no"', '"always"', '"on-failure"', '"unless-stopped"']);
  assert.deepEqual(labels(inService('restart = "|"')), ['no', 'always', 'on-failure', 'unless-stopped']);
  assert.deepEqual(labels(inService('init = |')), ['true', 'false']);
  assert.ok(labels(inService('memLimit = 256.|')).includes('mib'));
  assert.ok(labels(inService('memLimit = 256|'), { explicit: true }).includes('256.mib'));
  assert.ok(labels(inService('capAdd {\n      "|"')).includes('NET_ADMIN'));
  assert.ok(labels(inService('capAdd {\n      |'), { explicit: true }).includes('"NET_ADMIN"'));
  assert.ok(labels(inService('ulimits {\n      ["|"]')).includes('nofile'));
  assert.deepEqual(labels(inService('devices {\n      new |')), ['Device']);
  assert.match(chosen(inService('logging = |'), '{ … }', { explicit: true }), /\n {4}logging \{\n\s+driver = "json-file"/);
  assert.deepEqual(labels(inService('mounts {\n      ["/x"] = |'), { explicit: true }), ['{ volume }', '{ bind }', '{ tmpfs }']);
  assert.match(chosen(inService('mounts {\n      ["/x"] = |'), '{ bind }', { explicit: true }), /\["\/x"\] \{ bind = "\.\/config" \}/);
  assert.match(chosen(inService('ulimits {\n      ["nofile"] = |'), '{ soft; hard }', { explicit: true }), /\["nofile"\] \{ soft = 1024; hard = 2048 \}/);
});

test('entries are written by name', () => {
  assert.match(chosen(inService('ports {\n      |'), '["…"]', { explicit: true }), /\["web"\] \{ target = 80; published = 8080 \}/);
  assert.deepEqual(labels(inService('mounts {\n      |'), { explicit: true }), ['["…"] { volume }', '["…"] { bind }', '["…"] { tmpfs }']);
  assert.ok(labels(inService('mounts {\n      ["/data"] {\n        |'), { explicit: true }).includes('volume'));
});

test('a mount offers what goes with its kind', () => {
  const inside = written => labels(inService(`mounts {\n      ["/x"] {\n        ${written}|`), { explicit: true }).sort();
  assert.deepEqual(inside(''), ['bind', 'readOnly', 'tmpfs', 'volume']);
  assert.deepEqual(inside('volume = "data"\n        '), ['readOnly']);
  assert.deepEqual(inside('bind = "/srv"\n        '), ['expect', 'owner', 'propagation', 'readOnly', 'relabel']);
  assert.deepEqual(inside('tmpfs = true\n        '), ['mode', 'nodev', 'noexec', 'nosuid', 'size']);
  // One turned from a volume into another kind.
  assert.ok(inside('volume = null\n        ').includes('bind'));
});

test('every setting of a mount belongs to a kind', () => {
  const placed = new Set([...Object.keys(KINDS), ...Object.values(KINDS).flat()]);
  assert.deepEqual(Object.keys(data.classes.Mount.props).filter(name => !placed.has(name)), []);
  assert.deepEqual([...placed].filter(name => !data.classes.Mount.props[name]), []);
});

test('names declared in the recipe are offered, without the service itself', () => {
  assert.deepEqual(labels(inService('dependsOn {\n      |'), { explicit: true }), ['["db"]']);
  assert.deepEqual(labels(inService('dependsOn {\n      ["|"]')), ['db']);
  assert.deepEqual(labels(inService('networks {\n      |'), { explicit: true }), ['["default"]', '["back"]']);
  assert.deepEqual(labels(inService('secrets {\n      |'), { explicit: true }), ['["api-key"]']);
  assert.deepEqual(labels(inService('hooks {\n      beforeUp {\n        |'), { explicit: true }), ['["migrate"]']);
  assert.deepEqual(labels(inService('hooks {\n      beforeDown {\n        "|"')), ['migrate']);
  assert.deepEqual(labels(inService('mounts {\n      ["/d"] { volume = "|" }')), ['data']);
  assert.match(chosen(inService('dependsOn {\n      |'), '["db"]', { explicit: true }), /dependsOn \{\n {6}\["db"\] \{\}/);
});

test('the network is a word, or the network of another service', () => {
  assert.deepEqual(labels(inService('network = |'), { explicit: true }), ['"bridge"', '"host"', '"none"', '{ service = "db" }']);
  assert.deepEqual(labels(inService('network = "|"')), ['bridge', 'host', 'none']);
  assert.match(chosen(inService('network = |'), '{ service = "db" }', { explicit: true }), /\n {4}network \{ service = "db" \}\n/);
  assert.deepEqual(labels(inService('network { service = "|" }')), ['db']);
});

test('a health check can be turned off or written', () => {
  assert.deepEqual(labels(inService('healthcheck = |'), { explicit: true }), ['false', '{ … }']);
  assert.match(chosen(inService('healthcheck = |'), '{ … }', { explicit: true }), /healthcheck \{\n\s+test = "curl/);
});

test('dill. offers the helpers, and adds the import when it is missing', () => {
  const calls = ['variable', 'required', 'optional', 'restic', 'rclone'];
  assert.deepEqual(labels(inService('user = dill.|')), calls);
  const added = chosen(inService('user = dill.|'), 'required');
  assert.ok(added.startsWith(`amends "${schema}"\nimport "dill:helpers" as dill\n\n`), added);
  assert.match(added, /user = dill\.required\(""\)\n/);
  const imported = inService('user = dill.|').replace(head, `amends "${schema}"\nimport "dill:helpers" as dill\n\n`);
  assert.equal(chosen(imported, 'variable').split('import ').length, 2);
  assert.match(chosen(imported, 'variable'), /dill\.variable\("", "value"\)/);
  assert.match(chosen(imported.replace('user = ', 'cpuShares = '), 'variable'), /dill\.variable\("", 0\)/);
  assert.deepEqual(labels(inService('user = other.|')), []);
});

test('the helpers and the settings have their help', () => {
  const help = marked => { const { state, pos } = at(marked); return helpAt(state, pos); };
  const imported = inService('user = dill.requi|red("A")').replace(head, `${head}import "dill:helpers" as dill\n`);
  assert.equal(help(imported).name, 'dill.required');
  assert.match(help(imported).doc, /must be set/);
  assert.equal(help(inService('netw|ork = "host"')).cls, 'Service');
  assert.match(help(`${head}serv|ices {}\n`).doc, /containers of the stack/);
});

test('stack variables are offered by name', () => {
  for (const call of ['variable', 'required', 'optional']) {
    assert.deepEqual(labels(inService(`user = dill.${call}("|")`), { variables: ['PUID', 'TZ'] }), ['PUID', 'TZ']);
  }
  assert.deepEqual(labels(inService('user = read("env:|")'), { variables: ['TZ'] }), ['DILL_VAR_TZ']);
});

test('a Compose word finds the Dill name', () => {
  const { result } = at(inService('depends_|'));
  const found = result.options.find(o => o.label === 'depends_on');
  assert.equal(found.displayLabel, 'dependsOn');
  assert.equal(found.detail, 'Compose: depends_on');
});

test('GPUs start as all of them, and runtime finds them', () => {
  assert.ok(labels(inService('gp|')).includes('gpus'));
  assert.equal(at(inService('runtime|')).result.options.find(o => o.label === 'runtime').displayLabel, 'gpus');
});

test('the next step on an empty row', () => {
  const next = body => { const { state, pos } = at(inService(body)); return nextStep(state, pos); };
  assert.deepEqual(next('image = "nginx"\n    |'), ['ports', 'environment', 'mounts']);
  assert.deepEqual(next('ports {\n      |'), ['["…"]']);
  assert.deepEqual(next('dependsOn {\n      |'), ['["db"]']);
});

test('a building block is a piece of services', () => {
  assert.ok(labels('["web"] {\n  |\n}', { explicit: true, isFragment: true }).includes('image'));
});

test('an empty file offers somewhere to start, and each start is a stack', () => {
  assert.equal(labels('|', { explicit: true }).length, 4);
  for (const [label, , text] of starts(schema)) {
    const info = scan(text.replace(/\$\{([^}]*)\}/g, '$1'));
    assert.equal(info.unbalanced, false, label);
    assert.ok(info.blocks.find(b => b.name === 'services' && b.parent === info.root) || label === 'A job', label);
    assert.deepEqual(check(template(text).replace(/\$\{(?:\d+:)?([^}]*)\}/g, '$1').replace(/""/g, '"x"'), scan(template(text).replace(/\$\{(?:\d+:)?([^}]*)\}/g, '$1')), createModel(data), { ...baseOf(text), fragment: false }).map(p => p.message), [], label);
  }
});

test('every name written by hand is in the schema', () => {
  const model = createModel(data);
  for (const [cls, names] of Object.entries(COMMON)) for (const name of names) assert.ok(model.propOf(cls, name), `COMMON ${cls}.${name}`);
  for (const [cls, words] of Object.entries(COMPOSE)) for (const [ours] of Object.values(words)) assert.ok(model.propOf(cls, ours), `COMPOSE ${cls}.${ours}`);
  for (const [cls, names] of Object.entries(REFERS)) for (const name of Object.keys(names)) assert.ok(model.propOf(cls, name), `REFERS ${cls}.${name}`);
  for (const cls of [...Object.keys(BLOCKS), ...Object.keys(ROWS)]) assert.ok(model.has(cls), `BLOCKS ${cls}`);
  for (const name of Object.keys(PROPERTY)) assert.ok(model.propOf('Service', name), `PROPERTY ${name}`);
  for (const name of Object.keys(ENTRY)) assert.ok(['Recipe', 'Service', 'LifecycleHooks'].some(cls => model.propOf(cls, name)), `ENTRY ${name}`);
  assert.deepEqual(Object.keys(HELPERS).sort(), Object.keys(data.helpers).sort());
  // Each block of a class names only settings that it has, and no template
  // names a class.
  const bare = text => template(text).replace(/\$\{(?:\d+:)?([^}]*)\}/g, '$1');
  const blocks = [...Object.entries(BLOCKS).map(([cls, b]) => [cls, b[0].replace(/^new /, '')]), ...Object.entries(ROWS).flatMap(([cls, rows]) => rows.map(r => [cls, r[1]]))];
  for (const [cls, text] of blocks) {
    const names = scan(`x ${bare(text)}`).blocks.filter(b => b.parent).flatMap(b => [...b.set.keys()]);
    assert.ok(names.length, `${cls}: ${text}`);
    for (const name of names) assert.ok(model.propOf(cls, name), `${cls}.${name}`);
  }
  for (const text of [...blocks.map(b => b[1]), ...Object.values(PROPERTY), ...Object.values(ENTRY).flat().map(e => e[1])]) {
    assert.doesNotMatch(text, /new [A-Z]/);
  }
});

test('lists written as aliases are lists', () => {
  const model = createModel(data);
  for (const [cls, name] of [['Service', 'command'], ['Job', 'entrypoint'], ['ContainerSnapshot', 'save']]) {
    assert.deepEqual(model.container(model.propOf(cls, name).type), { kind: 'list', of: 'Arg' }, `${cls}.${name}`);
  }
  assert.equal(model.container(model.propOf('Service', 'mounts').type).kind, 'map');
});
