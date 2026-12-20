const test = require('node:test');
const assert = require('node:assert/strict');

test('managed fixture servers receive bounded graceful shutdown', () => {
  delete process.env.BRINE_FIXTURE_BASE_URL;
  delete process.env.BRINE_VISUAL_BASE_URL;
  delete process.env.BRINE_VISUAL_PASSWORD;
  process.env.BRINE_CREDENTIAL_FIXTURE_DIR = '/synthetic-browser-test-dir';
  const config = require('../playwright.config.js');
  assert.equal(config.webServer.length, 24);
  assert.equal(config.webServer.filter(server => server.command.includes('--synthetic-big-stack')).length, 1);
  assert.equal(config.webServer.filter(server => server.command.includes('--scenario unavailable')).length, 1);
  assert.equal(config.webServer.filter(server => server.command.includes('--synthetic-webhooks')).length, 1);
  assert.equal(config.webServer.filter(server => server.command.includes('--synthetic-retired')).length, 1);
  assert.equal(config.webServer.filter(server => server.command.includes('brine-fixture-hosts')).length, 5);
  assert.equal(config.webServer.filter(server => server.command.includes('--synthetic-backup')).length, 3);
  assert.equal(config.webServer.filter(server => server.command.includes('--synthetic-deployed')).length, 1);
  assert.equal(config.webServer.filter(server => server.command.includes('--synthetic-activity')).length, 3);
  assert.equal(config.webServer.filter(server => server.command.includes('--synthetic-managed-secrets')).length, 1);
  assert.equal(config.webServer.filter(server => server.command.includes('--synthetic-local-deploys')).length, 1);
  for (const server of config.webServer) {
    assert.deepEqual(server.gracefulShutdown, { signal: 'SIGTERM', timeout: 5000 });
  }
});
