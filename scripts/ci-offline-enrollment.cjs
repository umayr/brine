'use strict';
// Disposable, read-only packaged enrollment and cold-recovery fixture.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const http = require('node:http');
const net = require('node:net');
const {execFile, spawn} = require('node:child_process');
const {once} = require('node:events');
const {createHash} = require('node:crypto');
const {promisify} = require('node:util');
const {chromium, expect} = require('@playwright/test');
const exec = promisify(execFile);
const daemon = 'synthetic-ci-daemon';
const engineID = '11111111-1111-4111-8111-111111111111';
const containerID = 'a'.repeat(64);
const target = 'recovery-fixture';
const sensitive = [];
async function docker(...args) {
  try {
    const result = await exec('docker', ['--context', 'default', ...args], {timeout: 30000, maxBuffer: 1024 * 1024});
    return result.stdout.trim();
  } catch (error) {
    // Do not emit argv, stdout/stderr, or client errors that might echo the bundle.
    const stderr = error.stderr || '';
    const detail = [
      [/permission denied/i, 'permission denied'],
      [/address already in use|port is already allocated/i, 'address occupied'],
      [/invalid flag|flag provided but not defined|unknown flag/i, 'flag rejected'],
      [/requires Docker API|client version/i, 'Docker API incompatibility'],
      [/invalid daemon|invalid.*identity|invalid.*enrollment/i, 'invalid agent binding'],
      [/HTTPS.*(?:owner|private|permission)/i, 'private HTTPS configuration rejected'],
      [/cannot create new HTTPS credential directory/i, 'HTTPS credential directory creation rejected'],
      [/invalid mount|not a directory|no such file/i, 'missing or invalid fixture path'],
      [/remote registry.*(?:unavailable|initialize)/i, 'registry rejected'],
    ].find(([pattern]) => pattern.test(stderr))?.[1];
    const code = Number.isInteger(error.code) ? error.code : (error.killed ? 'timeout' : 'unavailable');
    throw new Error(`Docker ${args[0]} failed (${code}${detail ? ': ' + detail : ''})`);
  }
}
async function stage(name, operation) {
  try { return await operation(); }
  catch (error) { throw new Error(`${name}: ${error.message}`); }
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
  let mutations = 0, reads = 0, logReads = 0, browser, brine, agent;
  const followResponses = new Set();
  const labels = {'dill.managed': 'true', 'dill.stack': 'synthetic-stack', 'dill.service': 'synthetic-service'};
  const cids = new Set();
  const server = http.createServer((req, res) => {
    if (!['GET', 'HEAD'].includes(req.method)) { mutations++; res.writeHead(405).end(); return; }
    const url = new URL(req.url, 'http://fixture');
    const route = url.pathname.replace(/^\/v[0-9.]+(?=\/)/, '');
    if (route === '/_ping') { res.setHeader('API-Version', '1.47'); res.end('OK'); return; }
    res.setHeader('Content-Type', 'application/json');
    if (route === '/info') { res.end(JSON.stringify({ID: daemon, Name: daemon})); return; }
    if (route === '/version') { res.end(JSON.stringify({Version: '28.5.2', ApiVersion: '1.47', Os: 'linux', Arch: 'amd64'})); return; }
    if (route === '/containers/json') {
      reads++;
      res.end(JSON.stringify([{Id: containerID, Names: ['/synthetic-enrolled-service'], Image: 'synthetic:ci', ImageID: 'sha256:' + 'b'.repeat(64), Command: 'fixture', Created: 1700000000, Ports: [], Labels: labels, State: 'running', Status: 'Up'}])); return;
    }
    if (route === `/containers/${containerID}/json`) {
      res.end(JSON.stringify({Id: containerID, Name: '/synthetic-enrolled-service', Image: 'sha256:' + 'b'.repeat(64), Config: {Image: 'synthetic:ci', Labels: labels}, State: {Status: 'running', Running: true}, HostConfig: {LogConfig: {Type: 'json-file'}}})); return;
    }
    if (route === `/containers/${containerID}/logs` && url.searchParams.get('tail') === '100') {
      logReads++;
      const follow = url.searchParams.get('follow') === 'true';
      const data = Buffer.from((follow ? 'fixture live log' : 'fixture snapshot log ' + logReads) + '\n');
      const frame = Buffer.alloc(8);
      frame[0] = 1;
      frame.writeUInt32BE(data.length, 4);
      res.writeHead(200, {'Content-Type':'application/vnd.docker.raw-stream'});
      res.write(Buffer.concat([frame, data]));
      if (follow) {
        followResponses.add(res);
        res.on('close', () => followResponses.delete(res));
      } else res.end();
      return;
    }
    res.writeHead(404).end();
  });
  // Brine's own engine, apart from the enrolled target's: Brine's own agent
  // leaves Dill's state marker volume on it, and nothing else is allowed.
  const localMutations = [];
  const localEngine = http.createServer((req, res) => {
    const route = new URL(req.url, 'http://fixture').pathname.replace(/^\/v[0-9.]+(?=\/)/, '');
    if (!['GET', 'HEAD'].includes(req.method)) {
      // Recorded with whether the body is Dill's state marker volume; never
      // created, so Brine's own agent keeps asking.
      let body = '';
      req.on('data', chunk => { body += chunk; });
      req.on('end', () => {
        let marker = false;
        // Dill's marker: dill.state-marker=1 and the folder it names.
        try { const labels = JSON.parse(body).Labels || {}; marker = route === '/volumes/create' && labels['dill.state-marker'] === '1' && typeof labels['dill.state-dir'] === 'string' && labels['dill.state-dir'].startsWith('/'); } catch {}
        localMutations.push(req.method + ' ' + route + (marker ? ' (state marker)' : ''));
        res.writeHead(405).end();
      });
      return;
    }
    if (route === '/_ping') { res.setHeader('API-Version', '1.47'); res.end('OK'); return; }
    res.setHeader('Content-Type', 'application/json');
    if (route === '/info') { res.end(JSON.stringify({ID: 'brine-own-engine', Name: 'brine-own-engine'})); return; }
    if (route === '/version') { res.end(JSON.stringify({Version: '28.5.2', ApiVersion: '1.47', Os: 'linux', Arch: 'amd64'})); return; }
    if (route === '/containers/json' || route === '/images/json') { res.end('[]'); return; }
    if (route === '/volumes') { res.end(JSON.stringify({Volumes: [], Warnings: null})); return; }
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
  const dill = p('dill');
  const dillCLI = async (...args) => {
    try { return (await exec(dill, args, {timeout: 10000, maxBuffer: 65536})).stdout.trim(); }
    catch (error) { throw new Error(`bundled Dill CLI failed (${Number.isInteger(error.code) ? error.code : 'unavailable'})`); }
  };
  async function launchAgent(args, port) {
    const child = spawn(dill, args, {stdio:'ignore'});
    agent = {child, exited: once(child, 'exit').catch(() => [])};
    await once(child, 'spawn');
    await expect.poll(() => new Promise(resolve => {
      if (child.exitCode !== null || child.signalCode !== null) return resolve(false);
      const conn = net.createConnection(port, '127.0.0.1');
      conn.once('connect', () => { conn.destroy(); resolve(true); });
      conn.once('error', () => { conn.destroy(); resolve(false); });
      conn.setTimeout(500, () => { conn.destroy(); resolve(false); });
    }), {timeout: 10000}).toBe(true);
  }
  async function stopAgent() {
    if (!agent) return;
    const {child, exited} = agent;
    if (child.exitCode === null && child.signalCode === null) child.kill('SIGTERM');
    const kill = setTimeout(() => child.kill('SIGKILL'), 2000);
    try { await exited; } finally { clearTimeout(kill); agent=undefined; }
  }
  let reserves = [];
  try {
    await new Promise((resolve, reject) => server.once('error', reject).listen(p('engine/target.sock'), resolve));
    await new Promise((resolve, reject) => localEngine.once('error', reject).listen(p('engine/local.sock'), resolve));
    reserves = [await reserve(), await reserve()];
    const agentPort = reserves[0].address().port, brinePort = reserves[1].address().port;
    await stage('extract and verify packaged Dill', async () => {
      const imageContainer = await docker('create', 'brine:ci');
      assert.match(imageContainer, /^[a-f0-9]{64}$/);
      cids.add(imageContainer);
      await docker('cp', imageContainer + ':/usr/local/bin/dill', dill);
      await docker('rm', '-v', imageContainer);
      cids.delete(imageContainer);
      fs.chmodSync(dill, 0o700);
      const expected = (await docker('run', '--rm', '--entrypoint', 'sha256sum', 'brine:ci', '/usr/local/bin/dill')).split(/\s+/)[0];
      assert.match(expected, /^[a-f0-9]{64}$/);
      assert.equal(createHash('sha256').update(fs.readFileSync(dill)).digest('hex'), expected);
      assert.equal(await dillCLI('version'), 'v0.28.0');
    });
    const credentialsDir = p('agent/credentials');
    await stage('initialize bundled Dill HTTPS credentials', () => dillCLI('agent', 'init-https', '--dir', credentialsDir));
    const agentArgs = ['agent', '--https-listen', '127.0.0.1:' + agentPort, '--https-dir', credentialsDir, '--engine-socket', p('engine/target.sock'), '--engine-id', engineID, '--generation', '1', '--daemon-id', daemon];
    const bundle = await stage('export synthetic monitor bundle', () => dillCLI(...agentArgs, '--print-https-pairing'));
    sensitive.push(bundle);
    let token;
    try { token = JSON.parse(bundle).token; } catch { throw new Error('monitor bundle is not valid JSON'); }
    assert.ok(typeof token === 'string' && token.length > 10);
    sensitive.push(token);
    await close(reserves[0]); reserves[0] = null;
    await stage('launch monitor-only agent', () => launchAgent(agentArgs, agentPort));
    const common = ['--remote-registry-dir', '/registry', '--engine-socket', '/engine/local.sock'];
    const brineMounts = (data, registry) => [...user, ...network, ...mount(data, '/data'), ...mount(registry, '/registry'), ...mount('engine', '/engine', true), '-e', 'BRINE_AUTH_USER=', '-e', 'BRINE_AUTH_PASSWORD=', '-e', 'BRINE_API_TOKEN='];
    await stage('initialize Brine remote registry', () => docker('run', '--rm', ...brineMounts('data', 'registry'), 'brine:ci', ...common, '--init-remote-registry'));
    const start = (data, registry) => stage(`launch Brine with ${data}`, () => run(...brineMounts(data, registry), '--no-healthcheck', 'brine:ci', ...common, '--remote-enabled', '--remote-timeout', '4s', '--bind', '127.0.0.1', '--port', String(brinePort)));
    await close(reserves[1]); reserves[1] = null;
    brine = await start('data', 'registry');
    const base = 'http://127.0.0.1:' + brinePort;
    const ready = async () => expect.poll(async () => { try { return (await fetch(base + '/api/health', {signal: AbortSignal.timeout(1000)})).status; } catch { return 0; } }, {timeout: 20000}).toBe(200);
    await ready();
    const credentials = JSON.parse(fs.readFileSync(p('data/credentials.json'), 'utf8'));
    assert.ok(credentials.user && credentials.password && credentials.api_token);
    sensitive.push(credentials.password, credentials.api_token);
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
    const readsBeforeRestore = reads;
    await inventory();
    assert.ok(reads > readsBeforeRestore, 'restored inventory did not contact the target');
    assert.equal(pairPosts, 0);
    assert.ok(fs.readFileSync(p('recovered-registry/targets.json')).equals(originalRegistry), 'read mutated the restored registry');
    assert.ok(fs.readFileSync(p('recovered-data/credentials.json')).equals(fs.readFileSync(p('backup-data/credentials.json'))), 'restored credentials differed');
    const details = await page.goto(base + `/remote/inspect?host=${target}&container=${containerID}`);
    assert.equal(details.status(), 200, 'restored monitor session could not inspect the same container');
    const showLogs = page.getByRole('button', {name:'Show last 100 log lines'});
    const followLogs = page.getByLabel('Follow live logs', {exact:false});
    const logStatus = page.locator('#status');
    const logOutput = page.locator('#log-output');
    let logPosts = 0;
    page.on('request', r => { if (r.method() === 'POST' && new URL(r.url()).pathname === '/remote/logs') logPosts++; });
    await showLogs.click();
    await expect(logOutput).toContainText('fixture snapshot log 1');
    await expect(logStatus).toHaveText('Log stream ended: complete');
    await followLogs.check();
    await showLogs.click();
    await expect(logOutput).toContainText('fixture live log');
    assert.equal(logReads, 2);
    await stopAgent();
    await expect(logStatus).toContainText(/unavailable|incomplete/i);
    assert.equal(logPosts, 2, 'an interrupted read posted another request');
    const outage = await page.request.get(base + '/remote/inventory?host=' + target, {timeout: 10000});
    assert.equal(outage.status(), 503);
    const outageBody = await outage.text();
    assert.ok(!outageBody.includes(token));
    assert.match(outageBody, /inventory unavailable/i);
    assert.match(outageBody, /container list is unknown/i);
    assert.doesNotMatch(outageBody, /verified inventory returned no/i);
    await stage('restart original monitor with unchanged credentials', () => launchAgent(agentArgs, agentPort));
    await expect.poll(async () => (await page.request.get(base + '/remote/inventory?host=' + target)).status(), {timeout:15000}).toBe(200);
    assert.equal(logPosts, 2, 'recovery replayed a previously interrupted read');
    await followLogs.uncheck();
    await showLogs.click();
    await expect(logOutput).toContainText('fixture snapshot log 3');
    await expect(logOutput).not.toContainText('fixture live log');
    await expect(logStatus).toHaveText('Log stream ended: complete');
    assert.equal(logReads, 3);
    assert.equal(logPosts, 3);
    assert.equal(pairPosts, 0);
    assert.ok(fs.readFileSync(p('recovered-registry/targets.json')).equals(originalRegistry), 'outage or reload rewrote registry');
    assert.equal(mutations, 0);
    assert.ok(localMutations.length > 0, "Brine's own agent did not leave its state marker");
    assert.ok(localMutations.every(m => m === 'POST /volumes/create (state marker)'), 'Brine changed its own engine beyond the state marker: ' + localMutations.join(', '));
    console.log('Packaged enrollment, cold recovery, agent outage, explicit fresh log tail and zero engine mutations verified');
  } finally {
    for (const s of reserves) if (s) await close(s);
    if (browser) await browser.close();
    await stopAgent();
    for (const id of cids) { try { await docker('rm', '-fv', id); } catch { console.error('Failed to remove fixture container ' + id); } }
    for (const response of followResponses) response.destroy();
    server.closeAllConnections();
    if (server.listening) await close(server);
    localEngine.closeAllConnections();
    if (localEngine.listening) await close(localEngine);
    fs.rmSync(root, {recursive: true, force: true});
  }
}
main().catch(err => {
  let message = err.message;
  for (const secret of sensitive) if (secret) message = message.replaceAll(secret, '[redacted]');
  console.error('Offline enrollment fixture failed:', message);
  process.exitCode = 1;
});
