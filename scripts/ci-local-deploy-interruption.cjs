// Qualify the packaged recovery of a local deploy that Brine's own agent was
// running when Brine was killed: the record reads unknown, the stack refuses to
// plan or deploy until someone acknowledges it, and the next deploy works.
// Disposable GitHub-hosted runners only; everything is scoped to one run's names.
'use strict';
const assert = require('node:assert/strict');
const { execFileSync } = require('node:child_process');
const { randomBytes, createHash } = require('node:crypto');
const fs = require('node:fs');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');
const { chromium, expect } = require('@playwright/test');

assert.equal(process.env.GITHUB_ACTIONS, 'true');
assert.equal(process.env.RUNNER_ENVIRONMENT, 'github-hosted');
assert.equal(process.platform, 'linux');
for (const key of ['DOCKER_HOST', 'DOCKER_CONTEXT', 'DOCKER_TLS_VERIFY', 'DOCKER_CERT_PATH']) {
  assert.ok(!process.env[key], `${key} overrides are forbidden`);
}
const run = (cmd, args, opts = {}) => execFileSync(cmd, args, { encoding: 'utf8', timeout: 180000, ...opts }).trim();
const docker = (...args) => run('docker', ['--context', 'default', ...args]);
function dockerMaybe(...args) { try { return docker(...args); } catch { return null; } }
function ignore(fn) { try { fn(); } catch (e) { console.error(`cleanup: ${e.message}`); } }
assert.equal(JSON.parse(docker('context', 'inspect', 'default'))[0].Endpoints.docker.Host, 'unix:///var/run/docker.sock');

const prefix = `brine-interrupt-${randomBytes(8).toString('hex')}`;
const name = `${prefix}-app`;
const password = randomBytes(24).toString('hex');
const token = randomBytes(24).toString('hex');
console.log(`::add-mask::${password}\n::add-mask::${token}`);
const root = fs.mkdtempSync(path.join(os.tmpdir(), 'brine-interrupt-'));
const local = n => path.join(root, n);
const markersBefore = new Set((dockerMaybe('volume', 'ls', '-q', '--filter', 'label=dill.state-marker') || '').split(/\s+/).filter(Boolean));
let browser, cid, proxy, held, holdCreate = false, mutations = [];
const sockets = new Set();

// Brine reaches the runner's engine only through this proxy, which can hold
// Dill's container create so that Brine is killed in the middle of an apply.
function startProxy() {
  proxy = http.createServer((req, res) => {
    const route = new URL(req.url, 'http://engine').pathname.replace(/^\/v\d+\.\d+(?=\/)/, '');
    if (!['GET', 'HEAD'].includes(req.method)) mutations.push(`${req.method} ${route}`);
    if (holdCreate && req.method === 'POST' && route === '/containers/create') {
      holdCreate = false;
      held = res; // never forwarded: no container is created
      return;
    }
    const up = http.request({ socketPath: '/var/run/docker.sock', method: req.method, path: req.url, headers: req.headers }, answer => {
      res.writeHead(answer.statusCode, answer.headers);
      answer.pipe(res);
    });
    up.on('error', err => res.destroy(err));
    // A streaming answer (events, wait, logs) ends with Brine's side, or its
    // engine connection would keep this script from exiting.
    res.on('close', () => up.destroy());
    req.pipe(up);
  });
  proxy.on('connection', s => { sockets.add(s); s.on('close', () => sockets.delete(s)); });
  return new Promise((resolve, reject) => proxy.once('error', reject).listen(local('engine/docker.sock'), () => {
    fs.chmodSync(local('engine/docker.sock'), 0o666);
    resolve();
  }));
}

async function main() {
  const zip = local('schema.zip');
  run('curl', ['-fsSL', '--connect-timeout', '15', '--max-time', '120', '--retry', '2', '-o', zip, 'https://github.com/umayr/dill/releases/download/v0.29.0/dill%400.29.0.zip']);
  assert.equal(createHash('sha256').update(fs.readFileSync(zip)).digest('hex'), '660c3800ec9b13d23f3f2a072a3d15b33328668be4c4d88b86567bba729d9b5e');
  const schema = run('unzip', ['-p', zip, 'dill.pkl']);
  docker('image', 'inspect', 'brine:ci');
  docker('pull', 'docker.io/library/alpine:3.22');
  fs.mkdirSync(local('data'), { mode: 0o700 });
  fs.mkdirSync(local('engine'), { mode: 0o755 });
  await startProxy();

  let base;
  async function start() {
    cid = run('docker', ['--context', 'default', 'run', '-d', '--name', `${prefix}-brine-${Date.now()}`, '-p', '127.0.0.1::8080',
      '--user', `${process.getuid()}:${process.getgid()}`, '-v', `${local('data')}:/data`, '-v', `${local('engine')}:/engine`,
      '-e', 'BRINE_AUTH_PASSWORD', '-e', 'BRINE_API_TOKEN', 'brine:ci', '--bind', '0.0.0.0', '--engine-socket', 'unix:///engine/docker.sock'],
    { env: { ...process.env, BRINE_AUTH_PASSWORD: password, BRINE_API_TOKEN: token } });
    const port = docker('port', cid, '8080/tcp');
    assert.match(port, /^127\.0\.0\.1:\d+$/);
    base = `http://${port}`;
    try {
      await expect.poll(async () => { try { return (await fetch(`${base}/api/health`, { signal: AbortSignal.timeout(2000) })).status; } catch { return 0; } }, { timeout: 30000 }).toBe(200);
    } catch (err) {
      console.error(docker('logs', cid).split(password).join('[redacted]').split(token).join('[redacted]').slice(-2000));
      throw err;
    }
  }
  const api = (method, route, body, timeout = 120000) => fetch(base + route, {
    method, headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body), signal: AbortSignal.timeout(timeout),
  });
  async function login(page, destination) {
    await page.goto(`${base}/login?next=${encodeURIComponent(destination)}`);
    await page.locator('[name="user"]').fill('admin');
    await page.locator('[name="password"]').fill(password);
    await page.getByRole('button', { name: /sign in/i }).click();
    await expect(page).toHaveURL(base + destination);
  }
  const containers = () => (dockerMaybe('ps', '-aq', '--filter', `label=dill.stack=${name}`) || '').split(/\s+/).filter(Boolean);

  await start();
  const project = `amends "dill.pkl"\nconfig {\n name = "${name}"\n engine = "docker"\n services {\n  ["web"] {\n   image = "docker.io/library/alpine:3.22"\n   pullPolicy = "never"\n   command = List("sh", "-c", "sleep 600")\n  }\n }\n}\n`;
  assert.equal((await api('POST', '/api/stacks/', { name, pkl_content: project })).status, 201);
  assert.ok((await api('PUT', `/api/stacks/${name}/files/dill.pkl`, { content: schema })).ok);

  // 1. A deploy is held at Dill's container create, and Brine is killed there.
  holdCreate = true;
  const interrupted = api('POST', `/api/stacks/${name}/up`).then(r => r.text()).catch(e => `ended: ${e.message}`);
  await expect.poll(() => !!held, { timeout: 120000 }).toBe(true);
  docker('kill', '--signal', 'KILL', cid);
  docker('rm', cid);
  cid = undefined;
  held.destroy();
  held = undefined;
  const said = await interrupted;
  const requestId = (said.match(/\[brine\] request ([0-9a-f-]{8,})/) || [])[1];
  assert.equal(containers().length, 0, 'the held create reached the engine');

  // 2. After a restart the record reads unknown, and the stack is held.
  await start();
  browser = await chromium.launch();
  const page = await (await browser.newContext()).newPage();
  page.setDefaultTimeout(30000);
  await login(page, `/stacks/${name}`);
  await page.goto(`${base}/stacks/${name}?tab=history`);
  const history = page.locator('#stack-host-history');
  await expect(history).toContainText('This request has no final answer', { timeout: 30000 });
  const blocking = history.locator('[data-host-record]').first();
  await expect(blocking).toContainText('Unknown');
  if (requestId) await expect(blocking).toContainText(requestId.slice(0, 8));
  await expect(history.getByRole('button', { name: 'I inspected the host' })).toBeVisible();

  // 3. Plan and deploy are refused, and nothing reaches the engine.
  const before = mutations.length;
  await page.goto(`${base}/stacks/${name}`);
  await page.locator('#host-plan-button').click();
  await expect(page.locator('#plan-result')).toContainText('An earlier request is not resolved');
  const refused = await api('POST', `/api/stacks/${name}/up`, undefined, 30000);
  assert.ok(refused.status >= 400, `deploy was not refused: HTTP ${refused.status}`);
  assert.match(await refused.text(), /No operation was started/);
  assert.deepEqual(mutations.slice(before), [], 'a refused request reached the engine');

  // 4. Acknowledging records it; the outcome stays unknown.
  await page.goto(`${base}/stacks/${name}?tab=history`);
  page.once('dialog', dialog => dialog.accept());
  await history.getByRole('button', { name: 'I inspected the host' }).click();
  await expect(history).toContainText('Acknowledged: someone inspected the host. The outcome stays unknown.');
  await page.reload();
  await expect(history).toContainText('Acknowledged: someone inspected the host.', { timeout: 30000 });
  await expect(history).not.toContainText('This request has no final answer');

  // 5. The next deploy is reviewed, applied once and succeeds.
  await page.goto(`${base}/stacks/${name}`);
  let applies = 0;
  page.on('request', r => { if (r.method() === 'POST' && new URL(r.url()).pathname === `/web/stacks/${name}/host/apply`) applies++; });
  await page.locator('#host-plan-button').click();
  const review = page.locator('[data-host-review]');
  await review.waitFor({ state: 'visible' });
  await review.locator('[data-host-apply-button]').click();
  await expect(review.locator('[data-host-final] [data-host-record]')).toContainText('Succeeded', { timeout: 120000 });
  assert.equal(applies, 1);
  const ids = containers();
  assert.equal(ids.length, 1, 'expected one Dill-owned service container');
  assert.equal(docker('inspect', '--format', '{{.State.Status}}', ids[0]), 'running');

  // The records keep no credential.
  const records = local('data/host-deploys');
  for (const file of fs.readdirSync(records, { recursive: true })) {
    const p = path.join(records, file);
    if (!fs.statSync(p).isFile()) continue;
    const raw = fs.readFileSync(p, 'utf8');
    assert.ok(!raw.includes(password) && !raw.includes(token), 'a deploy record contains a credential');
  }
  console.log('Packaged local deploy interruption: killed mid-apply, the record read unknown after restart; plan and deploy were refused with nothing sent until it was acknowledged; the next reviewed deploy succeeded.');
}

main().catch(error => { console.error(error.stack || error); process.exitCode = 1; }).finally(async () => {
  if (held) held.destroy();
  if (browser) await browser.close().catch(() => {});
  if (cid) ignore(() => docker('rm', '-f', cid));
  for (const id of (dockerMaybe('ps', '-aq', '--filter', `label=dill.stack=${name}`) || '').split(/\s+/).filter(Boolean)) ignore(() => docker('rm', '-fv', id));
  for (const id of (dockerMaybe('network', 'ls', '-q', '--no-trunc', '--filter', `label=dill.stack=${name}`) || '').split(/\s+/).filter(Boolean)) ignore(() => docker('network', 'rm', id));
  for (const id of (dockerMaybe('volume', 'ls', '-q', '--filter', `label=dill.stack=${name}`) || '').split(/\s+/).filter(Boolean)) ignore(() => docker('volume', 'rm', id));
  // The state marker this run's Brine left, and no other.
  for (const v of (dockerMaybe('volume', 'ls', '-q', '--filter', 'label=dill.state-marker') || '').split(/\s+/).filter(Boolean)) if (!markersBefore.has(v)) ignore(() => docker('volume', 'rm', v));
  for (const s of sockets) s.destroy();
  if (proxy) { proxy.closeAllConnections(); await new Promise(resolve => proxy.close(resolve)); }
  fs.rmSync(root, { recursive: true, force: true });
  // Cleanup is done; no handle left open may hold the job.
  process.exit(process.exitCode ?? 0);
});
