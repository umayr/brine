'use strict';
// Disposable GitHub-hosted runners only. Exercise the bundled Dill's retained-resource behavior.
const assert = require('node:assert/strict');
const { execFileSync } = require('node:child_process');
const { randomBytes, createHash } = require('node:crypto');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { setTimeout: sleep } = require('node:timers/promises');
const { chromium } = require('playwright');

assert.equal(process.env.GITHUB_ACTIONS, 'true');
assert.equal(process.env.RUNNER_ENVIRONMENT, 'github-hosted');
assert.equal(process.platform, 'linux');
assert.equal(process.arch, 'x64');
for (const key of ['DOCKER_HOST', 'DOCKER_CONTEXT', 'DOCKER_TLS_VERIFY', 'DOCKER_CERT_PATH']) {
  assert.ok(!process.env[key], `${key} overrides are forbidden`);
}
const run = (cmd, args, opts = {}) => execFileSync(cmd, args, { encoding: 'utf8', timeout: 180000, ...opts }).trim();
const docker = (...args) => run('docker', ['--context', 'default', ...args]);
const endpoint = JSON.parse(docker('context', 'inspect', 'default'))[0].Endpoints.docker.Host;
assert.equal(endpoint, 'unix:///var/run/docker.sock');
// The preceding buildx step may leave its own helper container. Never touch
// existing resources; all fixture cleanup is scoped to generated IDs or names.
const prefix = `brine-recovery-${randomBytes(8).toString('hex')}`;
assert.match(prefix, /^brine-recovery-[0-9a-f]{16}$/);
const password = randomBytes(24).toString('hex');
const token = randomBytes(24).toString('hex');
console.log(`::add-mask::${password}\n::add-mask::${token}`);
const root = fs.mkdtempSync(path.join(os.tmpdir(), 'brine-recovery-'));
const alias = `${prefix}:fixture`;
const names = [`${prefix}-down`, `${prefix}-teardown`];
const owned = { containers: new Set(), networks: new Set(), volumes: new Set(), image: false };
let browser;
function ignore(fn) { try { fn(); } catch (e) { console.error(`cleanup: ${e.message}`); } }
function dockerMaybe(...args) { try { return docker(...args); } catch { return null; } }
async function request(base, url, method, body) {
  const response = await fetch(base + url, { method, headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' }, body: body === undefined ? undefined : JSON.stringify(body), signal: AbortSignal.timeout(120000) });
  const text = await response.text();
  assert.ok(response.ok, `${method} ${url}: HTTP ${response.status}: ${text}`);
  return text;
}
async function main() {
  const zip = path.join(root, 'schema.zip');
  run('curl', ['-fsSL', '--connect-timeout', '15', '--max-time', '120', '--retry', '2', '-o', zip, 'https://github.com/umayr/dill/releases/download/v0.29.0/dill%400.29.0.zip']);
  assert.equal(createHash('sha256').update(fs.readFileSync(zip)).digest('hex'), '660c3800ec9b13d23f3f2a072a3d15b33328668be4c4d88b86567bba729d9b5e');
  const schema = run('unzip', ['-p', zip, 'dill.pkl']);
  assert.ok(schema.length > 100);
  docker('image', 'inspect', 'brine:ci');
  docker('pull', 'docker.io/library/alpine:3.22');
  assert.equal(dockerMaybe('image', 'inspect', alias), null, 'fixture image already exists');
  // Teardown resolves image IDs. Give it a unique image, not an alias of a shared image ID.
  run('docker', ['--context', 'default', 'build', '-t', alias, '-'], {
    input: `FROM docker.io/library/alpine:3.22\nLABEL io.brine.cleanup=${prefix}\n`,
  });
  owned.image = true;
  const brine = run('docker', ['--context', 'default', 'run', '-d', '--name', `${prefix}-brine`, '-p', '127.0.0.1::8080', '-v', '/var/run/docker.sock:/var/run/docker.sock', '-e', 'BRINE_AUTH_PASSWORD', '-e', 'BRINE_API_TOKEN', 'brine:ci', '--bind', '0.0.0.0', '--engine-socket', 'unix:///var/run/docker.sock'],  { env: { ...process.env, BRINE_AUTH_PASSWORD: password, BRINE_API_TOKEN: token } });
  owned.containers.add(brine);
  const port = docker('port', brine, '8080/tcp');
  assert.match(port, /^127\.0\.0\.1:\d+$/);
  const base = `http://${port}`;
  let ready = false;
  for (let i = 0; i < 60; i++) {
    try { if ((await fetch(`${base}/api/health`, { signal: AbortSignal.timeout(2000) })).ok) { ready = true; break; } } catch {}
    await sleep(1000);
  }
  assert.ok(ready, 'Brine did not become healthy');
  browser = await chromium.launch();
  const page = await browser.newPage();
  page.setDefaultTimeout(30000);
  await page.goto(`${base}/login`);
  await page.locator('[name="user"]').fill('admin');
  await page.locator('[name="password"]').fill(password);
  await page.getByRole('button', { name: /sign in/i }).click();
  await page.waitForURL(`${base}/`);
  for (const [index, name] of names.entries()) {
    const volume = `${name}-state`;
    assert.equal(dockerMaybe('volume', 'inspect', volume), null, 'volume collision');
    const image = index ? alias : 'docker.io/library/alpine:3.22';
    const project = `amends "dill.pkl"\nconfig {\n name = "${name}"\n engine = "docker"\n services {\n  ["web"] {\n   image = "${image}"\n${index ? '   pullPolicy = "never"\n' : ''}   command = List("sh", "-c", "sleep 180")\n   mounts { new VolumeMount { volume = "state"; target = "/state" } }\n  }\n }\n volumes { ["state"] { name = "${volume}" } }\n}\n`;
    await request(base, '/api/stacks/', 'POST', { name, pkl_content: project });
    await request(base, `/api/stacks/${name}/files/dill.pkl`, 'PUT', { content: schema });
    // Track the unique volume before deployment so partial failures are cleaned too.
    owned.volumes.add(volume);
    const up = await request(base, `/api/stacks/${name}/up`, 'POST');
    assert.match(up, /\[brine:done\]/, 'deployment lacks terminal success marker');
    const ids = docker('ps', '-aq', '--filter', `label=dill.stack=${name}`).split(/\s+/).filter(Boolean);
    assert.equal(ids.length, 1, 'expected one Dill-owned service container');
    ids.forEach(id => owned.containers.add(id));
    const networks = JSON.parse(docker('inspect', ids[0]))[0].NetworkSettings.Networks;
    const networkIds = Object.values(networks).map(n => n.NetworkID);
    assert.equal(networkIds.length, 1, 'expected one stack network');
    const network = networkIds[0];
    assert.match(network, /^[a-f0-9]{64}$/);
    owned.networks.add(network);
    docker('volume', 'inspect', volume);
    console.log(`${name}: service=${ids[0]} network=${network} volume=${volume}`);
    // Local stacks deploy through Brine's own agent: Down and Teardown are
    // reviewed on the stack page, then applied once.
    await page.goto(`${base}/stacks/${name}`);
    let posts = 0;
    const action = index ? 'teardown' : 'down';
    const listener = req => { if (req.method() === 'POST' && new URL(req.url()).pathname === `/web/stacks/${name}/host/apply`) posts++; };
    page.on('request', listener);
    if (index) {
      const unconfirmed = await fetch(`${base}/api/stacks/${name}/teardown`, {
        method: 'POST', headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
        body: '{}', signal: AbortSignal.timeout(10000),
      });
      assert.equal(unconfirmed.status, 409);
      assert.equal(docker('inspect', '--format', '{{.State.Status}}', ids[0]), 'running');
    }
    await page.locator(index ? '#host-teardown-button' : '#host-down-button').click();
    const review = page.locator('[data-host-review]');
    await review.waitFor({ state: 'visible' });
    if (index) {
      // Brine checks the typed name before anything is sent.
      await review.locator('input[name="confirm"]').fill(name);
    }
    await review.locator('[data-host-apply-button]').click();
    const record = review.locator('[data-host-final] [data-host-record]');
    await record.filter({ hasText: /Succeeded|Failed|Unknown|Cancelled/ }).waitFor({ state: 'visible', timeout: 120000 });
    await sleep(2000); // a retry, if there were one, would have been sent by now
    assert.equal(posts, 1, 'unexpected retry');
    page.off('request', listener);
    const outcome = await record.innerText();
    const failed = /Failed/.test(outcome);
    const keptNetwork = /network[^\n]*\bkept\b/i.test(outcome);
    assert.ok(failed || (/Succeeded/.test(outcome) && keptNetwork), `${action} reported neither a failure nor a kept network: ${outcome.slice(-2000)}`);
    assert.equal(docker('ps', '-aq', '--filter', `id=${ids[0]}`), '', `${action} service container retained: ${outcome.slice(-2000)}`);
    assert.ok(dockerMaybe('network', 'inspect', network), 'original network not retained');
    assert.ok(dockerMaybe('volume', 'inspect', volume), 'volume not retained');
    console.log(`${action}: ${failed ? 'reported failed' : 'succeeded with the network kept'}; service removed, original network and volume retained`);
  }
}
main().catch(error => { console.error(error); process.exitCode = 1; }).finally(async () => {
  if (browser) await browser.close().catch(() => {});
  // Also recover partially deployed containers, only via the per-run stack label.
  for (const name of names) {
    const ids = dockerMaybe('ps', '-aq', '--filter', `label=dill.stack=${name}`);
    if (ids) ids.split(/\s+/).filter(Boolean).forEach(id => owned.containers.add(id));
    const nets = dockerMaybe('network', 'ls', '-q', '--no-trunc', '--filter', `label=dill.stack=${name}`, '--filter', 'label=dill.managed=true');
    if (nets) nets.split(/\s+/).filter(Boolean).forEach(id => owned.networks.add(id));
  }
  for (const id of owned.containers) if (dockerMaybe('container', 'inspect', id)) ignore(() => docker('rm', '-fv', id));
  for (const id of owned.networks) ignore(() => docker('network', 'rm', id));
  for (const volume of owned.volumes) if (dockerMaybe('volume', 'inspect', volume)) ignore(() => docker('volume', 'rm', volume));
  if (owned.image && dockerMaybe('image', 'inspect', alias)) ignore(() => docker('image', 'rm', alias));
  fs.rmSync(root, { recursive: true, force: true });
});
