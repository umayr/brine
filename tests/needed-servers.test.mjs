import assert from 'node:assert/strict';
import test from 'node:test';
import { neededServers } from './helpers/needed-servers.cjs';

const at = offset => ({ url: `http://127.0.0.1:${18000 + offset}/login` });
const servers = [82, 131, 270].map(at);
const env = { BRINE_FIXTURE_BASE_URL: 'http://127.0.0.1:18082', BRINE_HOSTS_CONTAINERS_BASE_URL: 'http://127.0.0.1:18270' };
const needed = (...args) => neededServers(servers, args, 18000, env);

test('a run that names its files starts only what they use', () => {
  assert.deepEqual(needed('test', 'tests/hosts-containers.spec.js:12'), [at(270)]);
  assert.deepEqual(needed('test', 'tests/ui.spec.js'), []);
});

test('any other run starts every server', () => {
  assert.deepEqual(needed('test'), servers);
  assert.deepEqual(needed('test', 'hosts'), servers);
  assert.deepEqual(needed('test', 'tests/no-such.spec.js'), servers);
});
