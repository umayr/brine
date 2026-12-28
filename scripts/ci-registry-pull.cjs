// Qualify a private pull on a disposable Linux CI daemon. Only synthetic
// credentials are used; registry HTTP is confined to the runner's loopback.
'use strict';
const { execFileSync } = require('node:child_process');
const assert = require('node:assert/strict');
const { randomBytes } = require('node:crypto');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { chromium, expect } = require('@playwright/test');
const stateMarker = require('./ci-state-marker.cjs');

const run = (command, args, input) => execFileSync(command, args, { encoding: 'utf8', timeout: 90000, input }).trim();
const docker = (...args) => run('docker', args);
const port = (cid, portNumber) => {
  const endpoint = docker('port', cid, `${portNumber}/tcp`);
  assert.match(endpoint, /^127\.0\.0\.1:\d+$/);
  return endpoint;
};
const waitStatus = (url, status) => expect.poll(async () => {
  try { return (await fetch(url, { signal: AbortSignal.timeout(2000) })).status; } catch { return 0; }
}, { timeout: 15000 }).toBe(status);

async function main() {
  assert.equal(process.platform, 'linux');
  assert.ok(process.env.BRINE_DISPOSABLE_ENGINE === 'yes' || process.env.GITHUB_ACTIONS === 'true');
  assert.ok(!process.env.DOCKER_HOST && !process.env.DOCKER_CONTEXT, 'engine overrides are not allowed');
  assert.equal(docker('context', 'show'), 'default');
  assert.equal(docker('context', 'inspect', 'default', '--format', '{{.Endpoints.docker.Host}}'), 'unix:///var/run/docker.sock');
  process.umask(0o077);
  const removeMarker = stateMarker(docker);
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'brine-private-pull-ci-'));
  const local = name => path.join(root, name);
  const credential = randomBytes(24).toString('hex');
  const user = 'pull-fixture';
  let registry, brine, ref, browser;
  try {
    for (const dir of ['auth', 'layer', 'seed-config']) fs.mkdirSync(local(dir), { mode: 0o700 });
    const hashed = run('docker', ['run', '--rm', '-i', '--entrypoint', 'htpasswd', 'httpd:2.4-alpine', '-nBi', user], `${credential}\n`);
    assert.ok(hashed.startsWith(`${user}:$2`), 'registry requires a bcrypt password');
    fs.writeFileSync(local('auth/htpasswd'), `${hashed}\n`, { mode: 0o600 });
    registry = docker('run', '-d', '-p', '127.0.0.1::5000',
      '-v', `${local('auth')}:/auth:ro`, '-e', 'REGISTRY_AUTH=htpasswd',
      '-e', 'REGISTRY_AUTH_HTPASSWD_REALM=Brine CI registry',
      '-e', 'REGISTRY_AUTH_HTPASSWD_PATH=/auth/htpasswd', 'registry:2.8.3');
    const endpoint = port(registry, 5000);
    await waitStatus(`http://${endpoint}/v2/`, 401);
    const host = endpoint.replace('127.0.0.1', 'localhost');
    ref = `${host}/fixture/private:v1`;
    fs.writeFileSync(local('layer/example'), 'disposable synthetic layer\n');
    run('tar', ['-C', local('layer'), '-cf', local('layer.tar'), '.']);
    docker('import', local('layer.tar'), ref);
    try {
      const seed = local('seed-config');
      const auth = Buffer.from(`${user}:${credential}`).toString('base64');
      fs.writeFileSync(path.join(seed, 'config.json'), JSON.stringify({ auths: { [host]: { auth } } }), { mode: 0o600 });
      docker('--config', seed, 'push', ref);
    } finally {
      fs.rmSync(local('seed-config'), { recursive: true, force: true });
    }
    docker('image', 'rm', ref);
    const hasRef = () => docker('image', 'ls', '--quiet', '--filter', `reference=${ref}`) !== '';
    assert.equal(hasRef(), false);

    brine = docker('run', '-d', '-p', '127.0.0.1::8080',
      '-v', '/var/run/docker.sock:/var/run/docker.sock', '--tmpfs', '/data:mode=0700', 'brine:ci', '--bind', '0.0.0.0',
      '--auth-user', 'operator', '--auth-password', 'synthetic-browser-only', '--api-token', 'synthetic-api-only');
    const base = `http://${port(brine, 8080)}`;
    await waitStatus(`${base}/api/health`, 200);
    browser = await chromium.launch();
    const page = await browser.newPage();
    await page.goto(`${base}/login?next=%2Fresources%2Fimages`);
    await page.locator('[name="user"]').fill('operator');
    await page.locator('[name="password"]').fill('synthetic-browser-only');
    await page.getByRole('button', { name: /sign in/i }).click();
    await expect(page).toHaveURL(`${base}/resources/images`);
    await page.getByRole('button', { name: 'Pull image', exact: true }).click();
    const dialog = page.getByRole('dialog', { name: 'Pull image' });
    const submit = dialog.getByRole('button', { name: 'Pull', exact: true });
    const output = dialog.getByRole('status');
    await dialog.getByLabel('Image reference').fill(ref);
    await submit.click();
    await expect(output).toContainText(/The image was not pulled\. The registry refused access/);
    assert.equal(hasRef(), false, 'unauthenticated pull must not install the private tag');

    await dialog.getByText('Private registry').click();
    const enter = async value => {
      await dialog.getByLabel('Registry host').fill(host);
      await dialog.getByLabel('Registry username').fill(user);
      await dialog.getByLabel('Registry password or token').fill(value);
    };
    await enter('synthetic-wrong-password');
    await submit.click();
    await expect(output).toContainText(/credentialed pull unavailable|engine reported an image pull error/i);
    assert.equal(hasRef(), false, 'wrong credential must not install the private tag');

    await enter(credential);
    await submit.click();
    await expect(output).toContainText('Engine finished reporting pull progress without an error', { timeout: 40000 });
    await expect(dialog.getByLabel('Registry password or token')).toHaveValue('');
    assert.equal(hasRef(), true, 'the credentialed pull must install precisely the private tag');
    assert.ok(!(await output.innerText()).includes(credential), 'pull output must not reflect the credential');
    console.log('Packaged private registry pull: anonymous and wrong credentials denied; valid one-time browser credentials installed the expected tag and cleared the form.');
  } finally {
    const errors = [];
    const clean = async action => { try { await action(); } catch (err) { errors.push(err); } };
    if (browser) await clean(() => browser.close());
    if (brine) await clean(() => docker('rm', '-fv', brine));
    await clean(removeMarker);
    if (ref) await clean(() => {
      if (docker('image', 'ls', '--quiet', '--filter', `reference=${ref}`)) docker('image', 'rm', ref);
    });
    if (registry) await clean(() => docker('rm', '-fv', registry));
    fs.rmSync(root, { recursive: true, force: true });
    if (errors.length) throw new AggregateError(errors, 'failed to clean up private registry fixtures');
  }
}

main().catch(err => { console.error(err.message); process.exitCode = 1; });
