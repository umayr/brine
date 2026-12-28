const { test, expect } = require('@playwright/test');
const { spawn, execFileSync } = require('node:child_process');
const fs = require('node:fs');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');
const { testPort, testURL } = require('./helpers/ports.cjs');
import { stackPath } from './helpers/stack.cjs';

// A real Brine, signed in to as planning needs, over a repository with one template and two
// stacks, and an engine that holds nothing but the volumes made in it.
const root = path.resolve(__dirname, '..');
const base = testURL(122);
const template = `open module web
extends "dill:schema"

import "dill:helpers" as dill

/// The image the app runs.
hidden appImage: ImageReference

engine = "docker"
services {
  ["web"] {
    image = appImage
    environment { ["DOMAIN"] = dill.required("DOMAIN") }
  }
}
`;
const stack = (from, name) => `amends "${from}"\n\nname = "${name}"\nappImage = "nginx:1.27"\n`;
let dir, brine, engine;
const password = 'fixture-only-not-a-secret';

async function signIn(page) {
  await page.goto(base + '/login');
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill(password);
  await page.getByLabel('Password', { exact: true }).press('Enter');
  await expect(page).not.toHaveURL(/\/login/);
}

function fakeEngine(socket) {
  const volumes = new Map();
  const answers = {
    '/version': { ApiVersion: '1.47', MinAPIVersion: '1.24', Version: '29.0.0', Os: 'linux', Arch: 'amd64', Components: [{ Name: 'Engine', Version: '29.0.0' }] },
    '/info': { ID: 'fake', ServerVersion: '29.0.0', OSType: 'linux', Architecture: 'x86_64', NCPU: 2, MemTotal: 4e9, SecurityOptions: [] },
    '/containers/json': [], '/images/json': [], '/networks': [],
  };
  const server = http.createServer((request, response) => {
    const at = new URL(request.url, 'http://engine').pathname.replace(/^\/v[\d.]+/, '');
    response.setHeader('Api-Version', '1.47');
    if (at === '/_ping') return response.end('OK');
    if (at === '/events') return;
    const answer = (body, status = 200) => response.writeHead(status, { 'Content-Type': 'application/json' }).end(JSON.stringify(body));
    if (request.method === 'POST' && at === '/volumes/create') {
      let body = '';
      request.on('data', part => { body += part; }).on('end', () => {
        const { Name, Labels } = JSON.parse(body);
        volumes.set(Name, { Name, Labels, Driver: 'local', Scope: 'local' });
        answer(volumes.get(Name), 201);
      });
      return;
    }
    const volume = volumes.get(at.replace('/volumes/', ''));
    if (request.method === 'GET' && at === '/volumes') return answer({ Volumes: [...volumes.values()] });
    if (request.method === 'GET' && volume) return answer(volume);
    if (request.method === 'GET' && at in answers) return answer(answers[at]);
    answer({ message: 'No such object' }, 404);
  });
  return new Promise(resolve => server.listen(socket, () => resolve(server)));
}

function write(folder, files) {
  for (const [name, content] of Object.entries(files)) {
    fs.mkdirSync(path.dirname(path.join(folder, name)), { recursive: true });
    fs.writeFileSync(path.join(folder, name), content);
  }
}

test.describe.configure({ mode: 'serial' });

test.beforeAll(async () => {
  test.setTimeout(180000);
  dir = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'brine-templates-')));
  const origin = path.join(dir, 'homelab');
  write(origin, { 'shared/web.pkl': template, 'blog/compose.pkl': stack('../shared/web.pkl', 'blog'), 'wiki/compose.pkl': stack('../shared/web.pkl', 'wiki') });
  const git = (...args) => execFileSync('git', ['-C', origin, '-c', 'user.name=t', '-c', 'user.email=t@example.invalid', '-c', 'commit.gpgsign=false', ...args]);
  git('init', '-q', '-b', 'main');
  git('add', '-A');
  git('commit', '-qm', 'stacks');
  // Brine wants its data folder for its own user only.
  fs.mkdirSync(path.join(dir, 'data'), { mode: 0o700 });
  // A stack of Brine's own that holds its template.
  write(path.join(dir, 'data', 'stacks', 'site'), { 'compose.pkl': stack('web.pkl', 'site'), 'web.pkl': template, 'meta.json': '{"name":"site"}' });
  const socket = path.join(dir, 'engine.sock');
  engine = await fakeEngine(socket);
  const bin = path.join(dir, 'brine');
  execFileSync('go', ['build', '-o', bin, './cmd/brine'], { cwd: root, stdio: 'inherit' });
  brine = spawn(bin, ['--port', String(testPort(122)), '--data-dir', path.join(dir, 'data'), '--secrets-dir', path.join(dir, 'secrets'), '--engine-socket', `unix://${socket}`], { stdio: 'ignore', env: { ...process.env, BRINE_AUTH_PASSWORD: password } });
  await expect.poll(() => fetch(base + '/login').then(r => r.ok, () => false), { timeout: 30000 }).toBe(true);
});

test.afterAll(() => {
  brine?.kill('SIGTERM');
  engine?.closeAllConnections();
  engine?.close();
  if (dir) fs.rmSync(dir, { recursive: true, force: true });
});

test('add one stack of a template, set its variable and plan', async ({ page }) => {
  await signIn(page);
  await page.goto(base + '/repositories');
  await page.getByLabel('Address').fill(path.join(dir, 'homelab'));
  await page.getByLabel('Address').press('Enter');
  await expect(page).toHaveURL(base + '/repositories/homelab');
  const table = page.getByRole('table', { name: 'Folders' });
  await expect(table.getByRole('row')).toHaveCount(3); // and no row for the template
  await table.getByRole('checkbox', { name: 'blog' }).check();
  await page.getByRole('button', { name: 'Add ticked' }).click();
  await table.getByRole('link', { name: 'blog', exact: true }).click();

  await page.locator('#tab-Variables').click();
  const unset = page.locator('[data-offered="DOMAIN"]');
  await unset.locator('[name="value"]').fill('blog.example.test');
  await unset.locator('[name="value"]').press('Enter');
  await page.locator('#tab-Variables').click();
  await expect(page.locator('#panel-Variables')).toContainText('DOMAIN');
  await expect(unset).toHaveCount(0);

  await page.goto(base + stackPath('blog'));
  await page.getByRole('group', { name: 'Stack actions' }).getByRole('button', { name: 'Plan', exact: true }).click();
  await expect(page.locator('#plan-result')).toContainText('nginx:1.27', { timeout: 60000 });
});

test('the editor completes a setting of the template', async ({ page }) => {
  await signIn(page);
  await page.goto(base + `${stackPath('site')}/edit`);
  await page.locator('.cm-content').click();
  await page.keyboard.press('ControlOrMeta+a');
  await page.keyboard.type('amends "web.pkl"\n\napp');
  const list = page.locator('.cm-tooltip-autocomplete');
  await expect(list).toContainText('appImage');
  await expect(list).toContainText('ImageReference');
  await expect(page.locator('.cm-tooltip')).toContainText(['The image the app runs.']);
});
