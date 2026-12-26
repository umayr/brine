// The quick checks: what they report, and above all what they must not.
import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import data from '../internal/editorschema/schema.json' with { type: 'json' };
import { check } from '../internal/web/assets/editor/checks.js';
import { baseOf, createModel } from '../internal/web/assets/editor/model.js';
import { scan } from '../internal/web/assets/editor/scan.js';

const model = createModel(data);
const run = (text, fragment = false) => check(text, scan(text), model, { ...baseOf(text), fragment });
const messages = text => run(text).map(p => p.message);

const HEAD = 'amends "package://pkg.ushd.ca/dill@0.32.0#/dill.pkl"\n';
const stack = (services, extra = '') => `${HEAD}${extra}config {\n  services {\n${services}\n  }\n}\n`;
const web = body => stack(`    ["web"] {\n      image = "nginx"\n      ${body}\n    }`);

// Apply a problem's fix.
const fixed = (text, problem) => text.slice(0, problem.fix.from) + problem.fix.insert + text.slice(problem.fix.to);

const examples = fileURLToPath(new URL('../dill/examples', import.meta.url));
for (const name of fs.readdirSync(examples, { recursive: true }).filter(n => n.endsWith('.pkl'))) {
  test(`no false alarm on ${name}`, () => assert.deepEqual(messages(fs.readFileSync(path.join(examples, name), 'utf8')), []));
}

const quiet = {
  'a default for every service': stack('    default {\n      restart = "always"\n      image = "nginx"\n    }\n    ["a"] {}\n    ["b"] { user = "1" }'),
  'a service amending a local': stack('    ["a"] = (base) { user = "1" }', 'local base = new Service { image = "x" }\n'),
  'a service made by a function': stack('    ["a"] = make("x")', 'local function make(i) = new Service { image = i }\n'),
  'a loop': stack('    for (n in IntSeq(1, 3)) {\n      ["a-\\(n)"] { dependsOn { new Dependency { service = "a-1" } } }\n    }'),
  'a spread': stack('    ["a"] { ...common }', 'local common = new Dynamic { image = "x" }\n'),
  'a condition': web('when (read?("env:X") != null) { restart = "always" } else { restart = "no" }'),
  'computed values': web('memLimit = 2 * 128.mib\n      restart = "un" + "less-stopped"\n      user = "\\(uid)"\n      ports { new Port { target = 80; published = port } }'),
  'a file that amends another': 'amends "base.pkl"\nconfig {\n  services {\n    ["a"] {\n      mounts { new VolumeMount { volume = "data"; target = "/d" } }\n      dependsOn { new Dependency { service = "db" } }\n    }\n  }\n}\n',
  'a helper module': 'value = 1\nconfig { anything = true }\n',
  'declared by a variable': `${HEAD}local vols = new Mapping { ["a"] {} }\nconfig {\n  volumes = vols\n  services { ["a"] { image = "x"; mounts { new VolumeMount { volume = "a"; target = "/a" } } } }\n}\n`,
  'a dependency that need not be there': web('dependsOn { new Dependency { service = "gone"; required = false } }'),
  'every form of gpus': stack('    ["a"] { image = "x"; gpus = "all" }\n    ["b"] { image = "x"; gpus = 2 }\n    ["c"] { image = "x"; gpus { "0"; "GPU-3a23c669" } }'),
  'two addresses for one port': stack('    ["a"] { image = "x"; ports { new Port { target = 1; published = 80; hostIp = "127.0.0.1" } } }\n    ["b"] { image = "x"; ports { new Port { target = 1; published = 80; hostIp = "127.0.0.2" } } }'),
  'sizes, times and other units': web('memLimit = 1.5.gib\n      stopGracePeriod = 1.min\n      shmSize = 64.mb\n      restartRetries = 3\n      groupAdd { 44; "video" }\n      cpus = 0.5'),
  "another module's class": `${HEAD}import "other.pkl"\nlocal x = new other.Service { colour = "red" }\nconfig { services {} }\n`,
};
for (const [name, text] of Object.entries(quiet)) test(`no false alarm: ${name}`, () => assert.deepEqual(messages(text), []));

const loud = [
  ['a misspelling', web('restrat = "always"'), /no “restrat”. Did you mean restart\?/],
  ['a Compose word', web('mem_limit = 1.gib'), /Compose's mem_limit is memLimit here/],
  ['a wrong fixed value', web('restart = "alway"'), /“alway” is not a restart value/],
  ['a missing unit', web('memLimit = 256'), /needs a unit, such as 256\.mib/],
  ['a quoted size', web('memLimit = "256m"'), /without quotes/],
  ['a quoted number', web('pidsLimit = "10"'), /Remove the quotes/],
  ['an undeclared volume', web('mounts { new VolumeMount { volume = "data"; target = "/d" } }'), /Volume “data” is not declared/],
  ['an unknown service', web('dependsOn { new Dependency { service = "db" } }'), /no service “db”/],
  ['one port twice', web('ports { new Port { target = 1; published = 80 }; new Port { target = 2; published = 80 } }'), /Host port 80 is already used on line 6/],
  ['a missing image', stack('    ["a"] {\n    }'), /Service “a” needs image/],
  ['a missing setting of a block', web('ports { new Port { published = 80 } }'), /Port needs target/],
];
for (const [name, text, message] of loud) {
  test(`reports ${name}, and its fix mends it`, () => {
    const found = run(text);
    assert.equal(found.length, 1, found.map(p => p.message).join('; '));
    assert.match(found[0].message, message);
    if (!found[0].fix) return;
    const mended = fixed(text, found[0]);
    assert.equal(scan(mended).unbalanced, false);
    // An added setting is empty until it is filled in, and then nothing is left.
    assert.deepEqual(messages(mended), []);
  });
}

test('unknown names are marked for every version of Dill\'s schema, not for a schema from elsewhere', () => {
  const text = web('newThing = 1\n      restart = "later"');
  const on = base => messages(text.replace(/^amends ".*"/m, `amends "${base}"`)).length;
  for (const base of ['package://pkg.ushd.ca/dill@0.33.0#/dill.pkl', 'dill:schema@0.33.0', 'dill:schema']) assert.equal(on(base), 2, base);
  for (const base of ['package://example.com/dill@0.33.0#/dill.pkl', 'https://example.com/dill.pkl', '@dill/dill.pkl']) assert.equal(on(base), 0, base);
});

test('the short name of the schema is known like its long address', () => {
  const long = web('mounts { new dill.VolumeMount { volume = "data"; target = "/d"; readonly = true } }').replace(HEAD, `${HEAD}import "package://pkg.ushd.ca/dill@0.33.0#/dill.pkl"\n`);
  const found = messages(long);
  assert.equal(found.length, 2, found.join('; '));
  for (const name of ['dill:schema', 'dill:schema@0.43.0']) {
    const short = long.replace(/^amends ".*"/, 'amends "dill:schema@0.43.0"').replace(/^import ".*"/m, `import "${name}" as dill`);
    assert.deepEqual(messages(short), found);
  }
});

test('a building block is checked as a service', () => {
  assert.equal(run('["a"] { restrat = "no" }', true).length, 1);
});

test('4,000 lines are read and checked quickly', () => {
  const services = Array.from({ length: 500 }, (_, i) => `    ["w${i}"] {\n      image = "x"\n      restart = "always"\n      ports { new Port { target = 80; published = ${9000 + i} } }\n      memLimit = 128.mib\n      user = "1000"\n    }`).join('\n');
  const text = stack(services);
  assert.ok(text.split('\n').length > 3500);
  const started = performance.now();
  assert.deepEqual(messages(text), []);
  assert.ok(performance.now() - started < 1000);
});
