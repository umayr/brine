// The suggestions, without a browser: what is offered at a marked place.
import test from 'node:test';
import assert from 'node:assert/strict';
import { CompletionContext } from '@codemirror/autocomplete';
import { EditorState } from '@codemirror/state';
import data from '../internal/editorschema/schema.json' with { type: 'json' };
import { completionSource, config, nextStep } from '../internal/web/assets/editor/complete.js';
import { createModel } from '../internal/web/assets/editor/model.js';
import { scan } from '../internal/web/assets/editor/scan.js';
import { fragment, schemaState } from '../internal/web/assets/editor/state.js';
import { BLOCKS, COMMON, COMPOSE, ENTRY, PROPERTY, starts, template } from '../internal/web/assets/editor/words.js';

const schema = 'package://pkg.ushd.ca/dill@0.32.0#/dill.pkl';
const head = `amends "${schema}"\n\n`;

// `|` marks the cursor.
function at(marked, { explicit = false, isFragment = false, variables = [] } = {}) {
  const pos = marked.indexOf('|');
  assert.ok(pos >= 0, 'no cursor');
  const state = EditorState.create({ doc: marked.replace('|', ''), extensions: [schemaState, fragment.of(isFragment), config.of({ schema, variables, snippets: [] })] });
  return { state, pos, result: completionSource(new CompletionContext(state, pos, explicit)) };
}
const labels = (marked, options) => at(marked, options).result?.options.map(o => o.label) ?? [];
const inService = body => `${head}config {\n  volumes {\n    ["data"] {}\n  }\n  services {\n    ["db"] {\n      image = "postgres"\n    }\n    ["web"] {\n      ${body}\n    }\n  }\n}\n`;

test('a service offers what is not set, needed and common first', () => {
  const { result } = at(inService('|'), { explicit: true });
  const byLabel = Object.fromEntries(result.options.map(o => [o.label, o]));
  assert.equal(byLabel.image.section.name, 'Needed');
  assert.equal(byLabel.ports.section.name, 'Common');
  assert.equal(byLabel.sysctls.section.name, 'More');
  assert.ok(byLabel.image.help, 'each row has its line of help');
  assert.ok(!labels(inService('image = "nginx"\n      |'), { explicit: true }).includes('image'));
});

test('an empty row takes no suggestions on its own', () => {
  assert.equal(at(inService('|')).result, null);
});

test('values, units, blocks and names from the file', () => {
  assert.deepEqual(labels(inService('restart = |')), ['"no"', '"always"', '"on-failure"', '"unless-stopped"']);
  assert.deepEqual(labels(inService('restart = "|"')), ['no', 'always', 'on-failure', 'unless-stopped']);
  assert.deepEqual(labels(inService('init = |')), ['true', 'false']);
  assert.ok(labels(inService('memLimit = 256.|')).includes('mib'));
  assert.ok(labels(inService('memLimit = 256|'), { explicit: true }).includes('256.mib'));
  assert.deepEqual(labels(inService('ports {\n        new |')), ['Port']);
  assert.deepEqual(labels(inService('mounts {\n        new |')), ['VolumeMount', 'BindMount', 'TmpfsMount']);
  assert.deepEqual(labels(inService('mounts {\n        new VolumeMount { volume = "|" }')), ['data']);
  assert.deepEqual(labels(inService('dependsOn {\n        new Dependency { service = "|" }')), ['db', 'web']);
  assert.deepEqual(labels(inService('networks {\n        new NetworkAttachment { network = "|" }')), ['default']);
  assert.ok(labels(inService('capAdd {\n        "|"')).includes('NET_ADMIN'));
  assert.ok(labels(inService('ulimits {\n        ["|"]')).includes('nofile'));
});

test('stack variables are offered by name inside read', () => {
  assert.deepEqual(labels(inService('user = read("env:|")'), { variables: ['PUID', 'TZ'] }), ['PUID', 'TZ']);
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
  const { state, pos } = at(inService('image = "nginx"\n      |'));
  assert.deepEqual(nextStep(state, pos), ['ports', 'environment', 'mounts']);
});

test('a building block is a piece of services', () => {
  assert.ok(labels('["web"] {\n  |\n}', { explicit: true, isFragment: true }).includes('image'));
});

test('an empty file offers somewhere to start, and each start is a stack', () => {
  assert.equal(labels('|', { explicit: true }).length, 4);
  for (const [label, , text] of starts(schema)) {
    const info = scan(text.replace(/\$\{([^}]*)\}/g, '$1'));
    assert.equal(info.unbalanced, false, label);
    assert.ok(info.blocks.find(b => b.name === 'services'), label);
  }
});

test('every name written by hand is in the schema', () => {
  const model = createModel(data);
  for (const [cls, names] of Object.entries(COMMON)) for (const name of names) assert.ok(model.propOf(cls, name), `COMMON ${cls}.${name}`);
  for (const [cls, words] of Object.entries(COMPOSE)) for (const [ours] of Object.values(words)) assert.ok(model.propOf(cls, ours), `COMPOSE ${cls}.${ours}`);
  for (const cls of Object.keys(BLOCKS)) assert.ok(model.has(cls), `BLOCKS ${cls}`);
  for (const name of Object.keys(PROPERTY)) assert.ok(model.propOf('Service', name), `PROPERTY ${name}`);
  for (const name of Object.keys(ENTRY)) assert.ok(model.propOf('Service', name) || model.propOf('DillConfig', name), `ENTRY ${name}`);
  // Each template names only classes and settings the schema has.
  const bare = text => template(text).replace(/\$\{(?:\d+:)?([^}]*)\}/g, '$1');
  for (const text of [...Object.values(BLOCKS).map(b => b[0]), ...Object.values(PROPERTY)]) {
    for (const block of scan(bare(text)).blocks.filter(b => b.type)) {
      assert.ok(model.has(block.type), `${text}: ${block.type}`);
      for (const name of block.set.keys()) assert.ok(model.propOf(block.type, name), `${text}: ${block.type}.${name}`);
    }
  }
});

test('an argument list that takes either form is one list of arguments', () => {
  const model = createModel(data);
  for (const [cls, name] of [['Service', 'command'], ['Job', 'entrypoint'], ['ExecTest', 'argv']]) {
    assert.deepEqual(model.container(model.propOf(cls, name).type), { kind: 'list', of: 'Arg' }, `${cls}.${name}`);
  }
});
