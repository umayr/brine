const test = require('node:test');
const assert = require('node:assert/strict');

test('managed fixture servers receive bounded graceful shutdown', () => {
  delete process.env.BRINE_FIXTURE_BASE_URL;
  delete process.env.BRINE_VISUAL_BASE_URL;
  delete process.env.BRINE_VISUAL_PASSWORD;
  process.env.BRINE_CREDENTIAL_FIXTURE_DIR = '/synthetic-browser-test-dir';
  const config = require('../playwright.config.js');
  assert.equal(config.webServer.length, 28);
  assert.equal(config.webServer.filter(server => server.command.includes('--synthetic-big-stack')).length, 1);
  assert.equal(config.webServer.filter(server => server.command.includes('--scenario unavailable')).length, 1);
  assert.equal(config.webServer.filter(server => server.command.includes('--synthetic-webhooks')).length, 2);
  assert.equal(config.webServer.filter(server => server.command.includes('--synthetic-retired')).length, 1);
  assert.equal(config.webServer.filter(server => server.command.includes('brine-fixture-hosts')).length, 5);
  assert.equal(config.webServer.filter(server => server.command.includes('--synthetic-backup')).length, 3);
  assert.equal(config.webServer.filter(server => server.command.includes('--synthetic-deployed')).length, 1);
  assert.equal(config.webServer.filter(server => server.command.includes('--synthetic-activity')).length, 3);
  assert.equal(config.webServer.filter(server => server.command.includes('--synthetic-managed-secrets')).length, 1);
  assert.equal(config.webServer.filter(server => server.command.includes('--synthetic-local-deploys')).length, 2);
  for (const server of config.webServer) {
    assert.deepEqual(server.gracefulShutdown, { signal: 'SIGTERM', timeout: 5000 });
  }
});

// Each run loads the config in a fresh process, since it sets process.env.
function loadConfig(extra) {
  const { execFileSync } = require('node:child_process');
  const env = Object.fromEntries(Object.entries(process.env).filter(([k]) => !k.startsWith('BRINE_')));
  const script = `const c = require(${JSON.stringify(require.resolve('../playwright.config.js'))});
    const env = Object.fromEntries(Object.entries(process.env).filter(([k]) => /^BRINE_.*(URL|PORT)$/.test(k)));
    console.log(JSON.stringify({ servers: c.webServer.map(s => ({ command: s.command, url: s.url })), env }));`;
  return JSON.parse(execFileSync(process.execPath, ['-e', script], { env: { ...env, BRINE_CREDENTIAL_FIXTURE_DIR: '/synthetic-browser-test-dir', ...extra }, encoding: 'utf8' }));
}
const portsOf = ({ servers, env }) => [
  ...servers.flatMap(s => [new URL(s.url).port, (s.command.match(/--port (\d+)/) || [])[1]].filter(Boolean)),
  ...Object.entries(env).map(([k, v]) => k.endsWith('_PORT') ? v : new URL(v).port),
].map(Number);

test('test ports keep their defaults and all follow BRINE_TEST_PORT_BASE', () => {
  const defaults = loadConfig({});
  const expected = [82, 83, 84, 85, 86, 87, 88, 89, 90, 91, 92, 93, 94, 95, 96, 97, 98, 131, 141, 150, 151, 152, 161, 260, 263, 270, 273, 276].map(o => 18000 + o);
  assert.deepEqual([...new Set(portsOf(defaults))].sort(), expected.sort());
  const urls = defaults.servers.map(s => new URL(s.url).port);
  assert.deepEqual(urls.filter((p, i) => urls.indexOf(p) !== i), [], 'two servers share a port');
  for (const server of defaults.servers) {
    const flag = server.command.match(/--port (\d+)/);
    if (flag) assert.equal(new URL(server.url).port, flag[1], server.command);
  }

  const shifted = loadConfig({ BRINE_TEST_PORT_BASE: '28000' });
  assert.equal(shifted.servers.length, defaults.servers.length);
  assert.deepEqual([...new Set(portsOf(shifted))].sort(), expected.map(p => p + 10000).sort());

  const { testPort } = require('./helpers/ports.cjs');
  process.env.BRINE_TEST_PORT_BASE = '28000';
  assert.equal(testPort(112), 28112);
  for (const bad of ['80', '65300', '18000.5', '-1', 'x']) {
    process.env.BRINE_TEST_PORT_BASE = bad;
    assert.throws(() => testPort(0), /BRINE_TEST_PORT_BASE/, bad);
  }
  delete process.env.BRINE_TEST_PORT_BASE;
  assert.equal(testPort(112), 18112);
});
