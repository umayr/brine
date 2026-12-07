'use strict';
// Disposable, read-only packaged enrollment and cold-recovery fixture.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const http = require('node:http');
const net = require('node:net');
const {execFile} = require('node:child_process');
const {promisify} = require('node:util');
const {chromium, expect} = require('@playwright/test');
const exec = promisify(execFile);
const daemon = 'synthetic-ci-daemon';
const engineID = '11111111-1111-4111-8111-111111111111';
const containerID = 'a'.repeat(64);
const target = 'recovery-fixture';
async function docker(...args) {
  try {
    const result = await exec('docker', ['--context', 'default', ...args], {timeout: 30000, maxBuffer: 1024 * 1024});
    return result.stdout.trim();
  } catch (_) { throw new Error('Disposable Docker command failed: ' + args[0]); }
}
async function reserve() {
  const s = net.createServer();
  await new Promise((resolve, reject) => s.once('error', reject).listen(0, '127.0.0.1', resolve));
  return s;
}
async function close(s) { await new Promise(resolve => s.close(resolve)); }
async function main() {
  assert.equal(process.platform, 'linux');
  assert.equal(process.env.GITHUB_ACTIONS, 'true');
  assert.equal(process.env.RUNNER_ENVIRONMENT, 'github-hosted');
  for (const key of ['DOCKER_HOST', 'DOCKER_CONTEXT', 'DOCKER_CONFIG', 'DOCKER_TLS_VERIFY', 'DOCKER_CERT_PATH']) assert.ok(!process.env[key], key + ' override forbidden');
  const context = JSON.parse(await docker('context', 'inspect', 'default'));
  assert.equal(context[0].Endpoints.docker.Host, 'unix:///var/run/docker.sock');
  process.umask(0o077);
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'brine-offline-enrollment-'));
  const p = name => path.join(root, name);
  for (const d of ['engine', 'agent', 'data', 'registry']) fs.mkdirSync(p(d), {mode: 0o700});
  let mutations = 0, reads = 0, browser, brine, agent;
  const cids = new Set();
  const server = http.createServer((req, res) => {
    if (!['GET', 'HEAD'].includes(req.method)) { mutations++; res.writeHead(405).end(); return; }
    const route = req.url.replace(/^\/v[0-9.]+(?=\/)/, '').split('?')[0];
    if (route === '/_ping') { res.setHeader('API-Version', '1.47'); res.end('OK'); return; }
    res.setHeader('Content-Type', 'application/json');
    if (route === '/info') { res.end(JSON.stringify({ID: daemon, Name: daemon})); return; }
    if (route === '/version') { res.end(JSON.stringify({Version: '28.5.2', ApiVersion: '1.47', Os: 'linux', Arch: 'amd64'})); return; }
    if (route === '/containers/json') {
      reads++;
      res.end(JSON.stringify([{Id: containerID, Names: ['/synthetic-enrolled-service'], Image: 'synthetic:ci', ImageID: 'sha256:' + 'b'.repeat(64), Command: 'fixture', Created: 1700000000, Ports: [], Labels: {'dill.managed': 'true', 'dill.stack': 'synthetic-stack', 'dill.service': 'synthetic-service'}, State: 'running', Status: 'Up'}])); return;
    }
    res.writeHead(404).end();
  });
  const run = async (...args) => { const id = await docker('run', '-d', ...args); assert.match(id, /^[a-f0-9]{64}$/); cids.add(id); return id; };
  const stop = async id => {
    if (!id) return;
    await docker('stop', '-t', '10', id);
    await docker('rm', '-v', id);
    cids.delete(id);
  };
  const mount = (from, to, ro = false) => ['-v', p(from) + ':' + to + (ro ? ':ro' : '')];
  const user = ['--user', process.getuid() + ':' + process.getgid()];
  const network = ['--network', 'host'];
  let reserves = [];
  try {
    await new Promise((resolve, reject) => server.once('error', reject).listen(p('engine/target.sock'), resolve));
    reserves = [await reserve(), await reserve()];
    const agentPort = reserves[0].address().port, brinePort = reserves[1].address().port;
    const agentMounts = [...user, ...network, ...mount('agent', '/agent'), ...mount('engine', '/engine', true), '--no-healthcheck', '--entrypoint', '/usr/local/bin/dill'];
    await docker('run', '--rm', ...agentMounts, 'brine:ci', 'agent', 'init-https', '--dir', '/agent/credentials');
    const agentArgs = ['agent', '--https-listen', '127.0.0.1:' + agentPort, '--https-dir', '/agent/credentials', '--engine-socket', '/engine/target.sock', '--engine-id', engineID, '--generation', '1', '--daemon-id', daemon];
    const bundle = await docker('run', '--rm', ...agentMounts, 'brine:ci', ...agentArgs, '--print-https-pairing');
    const token = JSON.parse(bundle).token;
    assert.ok(typeof token === 'string' && token.length > 10);
    await close(reserves[0]); reserves[0] = null;
    agent = await run(...agentMounts, 'brine:ci', ...agentArgs);
    await expect.poll(() => new Promise(resolve => {
      const conn = net.createConnection(agentPort, '127.0.0.1');
      conn.once('connect', () => { conn.destroy(); resolve(true); });
      conn.once('error', () => { conn.destroy(); resolve(false); });
      conn.setTimeout(500, () => { conn.destroy(); resolve(false); });
    }), {timeout: 15000}).toBe(true);
    const common = ['--remote-registry-dir', '/registry', '--engine-socket', '/engine/target.sock'];
    const brineMounts = (data, registry) => [...user, ...network, ...mount(data, '/data'), ...mount(registry, '/registry'), ...mount('engine', '/engine', true), '-e', 'BRINE_AUTH_USER=', '-e', 'BRINE_AUTH_PASSWORD=', '-e', 'BRINE_API_TOKEN='];
    await docker('run', '--rm', ...brineMounts('data', 'registry'), 'brine:ci', ...common, '--init-remote-registry');
    const start = async (data, registry) => run(...brineMounts(data, registry), '--no-healthcheck', 'brine:ci', ...common, '--remote-enabled', '--remote-timeout', '4s', '--bind', '127.0.0.1', '--port', String(brinePort));
    await close(reserves[1]); reserves[1] = null;
    brine = await start('data', 'registry');
    const base = 'http://127.0.0.1:' + brinePort;
    const ready = async () => expect.poll(async () => { try { return (await fetch(base + '/api/health', {signal: AbortSignal.timeout(1000)})).status; } catch { return 0; } }, {timeout: 20000}).toBe(200);
    await ready();
    const credentials = JSON.parse(fs.readFileSync(p('data/credentials.json'), 'utf8'));
    assert.ok(credentials.user && credentials.password && credentials.api_token);
    browser = await chromium.launch();
    const page = await browser.newPage(); page.setDefaultTimeout(20000);
    const login = async () => {
      await page.goto(base + '/login?next=%2Fremote');
      await page.locator('[name="user"]').fill(credentials.user);
      await page.locator('[name="password"]').fill(credentials.password);
      await page.getByRole('button', {name: /sign in/i}).click();
      await expect(page).toHaveURL(base + '/remote');
    };
    const anonymous = await fetch(base + '/remote/inventory?host=' + target, {redirect: 'manual', signal: AbortSignal.timeout(5000)});
    assert.ok([302, 303, 401].includes(anonymous.status), 'anonymous read should be denied');
    await login();
    const beforePair = fs.readFileSync(p('registry/targets.json'));
    const badPair = await page.request.post(base + '/remote/pair', {form:{id: target, address:'127.0.0.1:' + agentPort, bundle, _csrf:'invalid'}});
    assert.equal(badPair.status(), 403);
    assert.ok(fs.readFileSync(p('registry/targets.json')).equals(beforePair), 'denied pairing changed registry');
    await page.getByLabel('Target ID').fill(target);
    await page.getByLabel('Private IP and port').fill('127.0.0.1:' + agentPort);
    await page.getByLabel('Pairing bundle').fill(bundle);
    const paired = page.waitForResponse(r => new URL(r.url()).pathname === '/remote/pair' && r.request().method() === 'POST');
    await page.getByRole('button', {name: 'Pair HTTPS target'}).click();
    assert.equal((await paired).status(), 303);
    const inventory = async () => {
      const response = await page.request.get(base + '/remote/inventory?host=' + target);
      const body = await response.text();
      assert.equal(response.status(), 200); assert.ok(body.includes('synthetic-enrolled-service')); assert.ok(!body.includes(token));
      return body;
    };
    await inventory();
    assert.ok(reads > 0, 'the bundled Dill agent did not sample the synthetic engine');
    await stop(brine); brine = undefined;
    for (const src of ['data', 'registry']) {
      fs.cpSync(p(src), p('backup-' + src), {recursive: true, preserveTimestamps: true});
      fs.cpSync(p('backup-' + src), p('recovered-' + src), {recursive: true, preserveTimestamps: true});
    }
    const originalRegistry = fs.readFileSync(p('registry/targets.json'));
    assert.ok(fs.readFileSync(p('backup-registry/targets.json')).equals(originalRegistry), 'cold registry copy differed');
    for (const file of ['recovered-registry/targets.json', 'recovered-data/credentials.json']) {
      assert.equal(fs.statSync(p(file)).mode & 0o777, 0o600);
    }
    fs.cpSync(p('backup-data'), p('rejected-data'), {recursive: true});
    fs.cpSync(p('backup-registry'), p('rejected-registry'), {recursive: true});
    fs.unlinkSync(p('rejected-registry/targets.json'));
    const broken = await start('rejected-data', 'rejected-registry');
    assert.equal(await docker('wait', broken), '1', 'missing registry should prevent serving');
    const brokenLogs = await exec('docker', ['--context', 'default', 'logs', broken], {timeout: 5000});
    assert.ok((brokenLogs.stdout + brokenLogs.stderr).includes('remote registry unavailable or insecure'), 'startup did not reject the missing registry');
    await docker('rm', '-v', broken); cids.delete(broken);
    brine = await start('recovered-data', 'recovered-registry'); await ready();
    await page.context().clearCookies();
    let pairPosts = 0;
    page.on('request', r => { if (r.method() === 'POST' && new URL(r.url()).pathname === '/remote/pair') pairPosts++; });
    await login();
    const list = await page.request.get(base + '/remote'); const listBody = await list.text();
    assert.equal(list.status(), 200); assert.ok(listBody.includes(target)); assert.ok(!listBody.includes(token));
    await inventory(); assert.equal(pairPosts, 0);
    assert.ok(fs.readFileSync(p('recovered-registry/targets.json')).equals(originalRegistry), 'read mutated the restored registry');
    assert.ok(fs.readFileSync(p('recovered-data/credentials.json')).equals(fs.readFileSync(p('backup-data/credentials.json'))), 'restored credentials differed');
    await stop(agent); agent = undefined;
    const outage = await page.request.get(base + '/remote/inventory?host=' + target, {timeout: 10000});
    assert.equal(outage.status(), 503);
    const outageBody = await outage.text();
    assert.ok(!outageBody.includes(token));
    assert.match(outageBody, /inventory unavailable/i);
    assert.doesNotMatch(outageBody, /verified inventory returned no/i);
    assert.equal(mutations, 0);
    console.log('Packaged enrollment, cold recovery, outage and zero engine mutations verified');
  } finally {
    for (const s of reserves) if (s) await close(s);
    if (browser) await browser.close();
    for (const id of cids) { try { await docker('rm', '-fv', id); } catch { console.error('Failed to remove fixture container ' + id); } }
    server.closeAllConnections();
    if (server.listening) await close(server);
    fs.rmSync(root, {recursive: true, force: true});
  }
}
main().catch(err => { console.error('Offline enrollment fixture failed:', err.message); process.exitCode = 1; });
