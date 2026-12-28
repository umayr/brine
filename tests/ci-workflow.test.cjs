// What .github/workflows/ci.yml promises: which browser specs a run covers, and
// that the check main requires fails when any job did. Its steps run here as
// written, with stand-ins for the programs they call.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { execFileSync, spawnSync } = require('node:child_process');

const root = path.join(__dirname, '..');
const workflow = fs.readFileSync(path.join(root, '.github/workflows/ci.yml'), 'utf8');
const groups = require('./spec-groups.json');
const specs = fs.readdirSync(__dirname, { recursive: true }).filter(file => file.endsWith('.spec.js')).sort();

// The script of the step with this name.
function script(name) {
  const lines = workflow.split('\n');
  let at = lines.findIndex(line => line.trim() === `- name: ${name}`);
  assert.ok(at >= 0, `no step ${name}`);
  while (lines[at].trim() !== 'run: |') at++;
  const indent = lines[at].indexOf('run:') + 2;
  const body = [];
  for (const line of lines.slice(at + 1)) {
    if (line.trim() && line.search(/\S/) < indent) break;
    body.push(line.slice(indent));
  }
  return body.join('\n');
}

// A folder of its own, with programs that stand in for the real ones.
function sandbox(t, programs = {}) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'brine-ci-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  fs.mkdirSync(path.join(dir, 'bin'));
  for (const [name, body] of Object.entries(programs)) fs.writeFileSync(path.join(dir, 'bin', name), `#!/bin/sh\n${body}\n`, { mode: 0o755 });
  const env = { ...process.env, PATH: `${path.join(dir, 'bin')}${path.delimiter}${process.env.PATH}`, GIT_CONFIG_GLOBAL: '/dev/null', GIT_CONFIG_NOSYSTEM: '1' };
  return { dir, env };
}
// As a workflow runs a step's script.
const bash = (body, dir, env) => spawnSync('bash', ['-e', '-c', body], { cwd: dir, env, encoding: 'utf8' });

// What "Choose" says for a change from the files before to those after.
function choose(t, { event = 'pull_request', change = {}, remove = [] }) {
  const { dir, env } = sandbox(t);
  const git = (...args) => execFileSync('git', ['-c', 'user.name=t', '-c', 'user.email=t@example.test', ...args], { cwd: dir, env });
  const write = (file, text) => {
    fs.mkdirSync(path.dirname(path.join(dir, file)), { recursive: true });
    fs.writeFileSync(path.join(dir, file), text);
  };
  git('init', '-q');
  write('tests/spec-groups.json', JSON.stringify(groups));
  for (const file of remove) write(file, 'old');
  git('add', '-A');
  git('commit', '-qm', 'base');
  for (const [file, text] of Object.entries(change)) write(file, text);
  for (const file of remove) fs.rmSync(path.join(dir, file));
  git('add', '-A');
  git('commit', '-qm', 'change', '--allow-empty');
  const output = path.join(dir, '.git', 'output');
  const ran = bash(script('Choose'), dir, { ...env, GITHUB_EVENT_NAME: event, GITHUB_OUTPUT: output });
  assert.equal(ran.status, 0, ran.stderr);
  const said = Object.fromEntries(fs.readFileSync(output, 'utf8').trim().split('\n').map(line => line.split(/=(.*)/s, 2)));
  return { specs: said.specs, groups: said.groups ? JSON.parse(said.groups) : [] };
}

// The spec files the browser step hands to Playwright.
function handed(t, specs, group) {
  const { dir, env } = sandbox(t, {
    npx: 'exit 0',
    sudo: 'case "$1" in mktemp) mktemp -d "$SANDBOX/made.XXXXXX" ;; esac',
    npm: 'printf "%s\\n" "$@" > "$SANDBOX/npm-args"',
  });
  fs.mkdirSync(path.join(dir, 'tests'));
  fs.writeFileSync(path.join(dir, 'tests/spec-groups.json'), JSON.stringify(groups));
  const ran = bash(script('Browser regression tests'), dir, { ...env, SANDBOX: dir, SPECS: specs, GROUP: group });
  if (ran.status !== 0) return null;
  const args = fs.readFileSync(path.join(dir, 'npm-args'), 'utf8').trim().split('\n');
  assert.deepEqual(args.slice(0, 3), ['run', 'test:ui', '--']);
  return args.slice(3);
}

// What is wrong with these groups for these spec files.
function problems(groups, specs) {
  const listed = Object.values(groups).flat();
  return [
    ...specs.filter(spec => !listed.includes(spec)).map(spec => `${spec} is in no group`),
    ...[...new Set(listed.filter((spec, i) => listed.indexOf(spec) !== i))].map(spec => `${spec} is in two groups`),
    ...listed.filter(spec => !specs.includes(spec)).map(spec => `${spec} does not exist`),
    ...Object.keys(groups).filter(name => !groups[name].length).map(name => `group ${name} is empty`),
  ];
}

test('every browser spec is in exactly one group of tests/spec-groups.json', () => {
  assert.deepEqual(problems(groups, specs), []);
});

test('the group check sees a spec in none or two, a stale name and an empty group', () => {
  assert.deepEqual(problems({ a: ['x.spec.js', 'gone.spec.js'], b: ['x.spec.js'], c: [] }, ['x.spec.js', 'y.spec.js']),
    ['y.spec.js is in no group', 'x.spec.js is in two groups', 'gone.spec.js does not exist', 'group c is empty']);
});

test('a full run runs every group, and the groups together every spec once', t => {
  for (const run of [
    choose(t, { event: 'workflow_dispatch' }),
    choose(t, { change: { 'internal/web/web.go': 'page' } }),
    choose(t, { change: { 'tests/a.spec.js': 'spec', 'tests/helpers/ports.cjs': 'helper' } }),
    choose(t, { change: { 'tests/spec-groups.json': '{"a":["a.spec.js"],"b":["b.spec.js"]}', 'tests/a.spec.js': 'spec' } }),
  ]) {
    assert.equal(run.specs, '');
    assert.ok(run.groups.length > 1);
  }
  assert.deepEqual(choose(t, { event: 'push' }).groups, Object.keys(groups));
  const ran = Object.keys(groups).flatMap(group => handed(t, '', group));
  assert.deepEqual(ran.sort(), specs.map(spec => `tests/${spec}`));
});

test('a pull request that changes only specs runs exactly those', t => {
  const run = choose(t, { change: { 'tests/b.spec.js': 'b', 'tests/a.spec.js': 'a', 'README.md': 'docs' } });
  assert.deepEqual(run, { specs: 'tests/a.spec.js tests/b.spec.js', groups: ['chosen'] });
  assert.deepEqual(handed(t, run.specs, run.groups[0]), ['tests/a.spec.js', 'tests/b.spec.js']);
});

test('a pull request with nothing a page is made of runs no browser tests', t => {
  assert.deepEqual(choose(t, { change: { 'docs/x.md': 'x', 'internal/api/x_test.go': 'x' } }), { specs: '', groups: [] });
  assert.deepEqual(choose(t, { remove: ['tests/a.spec.js'] }), { specs: '', groups: [] });
});

test('a group that is not there fails its job rather than running something else', t => {
  assert.equal(handed(t, '', 'no-such-group'), null);
});

test('the required check fails unless every job passed or had nothing to do', t => {
  const { dir, env } = sandbox(t);
  const passes = (results, { merged = false, groups = '["a"]' } = {}) => {
    const needs = Object.fromEntries(['checks', 'choose', 'browser', 'go'].map(job => [job, { result: results[job] || 'success', outputs: {} }]));
    needs.choose.outputs.groups = groups;
    return bash(script('Check the results'), dir, { ...env, NEEDS: JSON.stringify(needs), MERGED: String(merged) }).status === 0;
  };
  assert.match(workflow, /\n  test:\n    name: Build and test\n    if: always\(\)\n    needs: \[checks, choose, browser, go\]\n/);
  assert.ok(passes({}));
  for (const job of ['checks', 'choose', 'browser', 'go']) {
    for (const result of ['failure', 'cancelled']) assert.ok(!passes({ [job]: result }), `${job} ${result}`);
  }
  assert.ok(!passes({ browser: 'skipped' }));
  assert.ok(passes({ browser: 'skipped' }, { merged: true }));
  assert.ok(passes({ browser: 'skipped' }, { groups: '' }));
  assert.ok(!passes({ go: 'skipped' }, { merged: true }));
});

// The vulnerability step over a scan that reports these findings.
function vulnerabilities(t, findings, scan = 0) {
  const { dir, env } = sandbox(t, {
    go: `echo "$*" >> "$SANDBOX/calls"
case "$*" in
  *"-mode convert"*) echo "readable report of $(grep -c finding) findings"; exit 3 ;;
  *"-format json"*) cat "$SANDBOX/scan.json"; exit ${scan} ;;
esac
exit 3`,
  });
  fs.writeFileSync(path.join(dir, 'scan.json'), findings.map(([osv, called]) =>
    JSON.stringify({ finding: { osv, trace: [called ? { function: 'F' } : { module: 'm' }] } })).join('\n'));
  const ran = bash(script('Vulnerability check'), dir, { ...env, SANDBOX: dir });
  const calls = fs.readFileSync(path.join(dir, 'calls'), 'utf8').trim().split('\n');
  return { passed: ran.status === 0, said: ran.stdout, scans: calls.filter(call => call.includes('./...')).length };
}

test('one vulnerability scan decides the step and is the report it prints', t => {
  const found = vulnerabilities(t, [['GO-2000-0001', true]]);
  assert.equal(found.passed, false);
  assert.match(found.said, /readable report of 1 findings\nReachable vulnerabilities:\nGO-2000-0001\n/);
  assert.equal(found.scans, 1);
  const allowed = vulnerabilities(t, [['GO-2026-5932', true], ['GO-2000-0001', false]]);
  assert.equal(allowed.passed, true);
  assert.match(allowed.said, /readable report of 2 findings/);
  assert.equal(vulnerabilities(t, [], 1).passed, false, 'a scan that failed passed');
});

test('the tools of the static checks are pinned, and their cache keys on where', () => {
  const job = workflow.slice(workflow.indexOf('\n  checks:'), workflow.indexOf('\n  choose:'));
  const makefile = fs.readFileSync(path.join(root, 'Makefile'), 'utf8');
  assert.match(job, /cache-dependency-path: \|\n\s+go\.sum\n\s+Makefile\n\s+\.github\/workflows\/ci\.yml\n/);
  assert.match(makefile, /^BUF_VERSION := v\d+\.\d+\.\d+$/m);
  const run = [...`${job}\n${makefile}`.matchAll(/go run \S+@(\S+)/g)].map(match => match[1]);
  assert.ok(run.length >= 4);
  for (const version of run) assert.match(version, /^(v\d+\.\d+\.\d+|\$\(BUF_VERSION\))$/);
});
