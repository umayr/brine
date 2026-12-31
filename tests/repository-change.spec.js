const { test, expect } = require('@playwright/test');
const { spawn, execFileSync } = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { testPort, testURL } = require('./helpers/ports.cjs');
const { stackPath } = require('./helpers/stack.cjs');

// A real Brine without an engine, over a bare repository made here. One page,
// signed in once, goes through the life of a change.
const root = path.resolve(__dirname, '..');
const base = testURL(101);
const password = 'fixture-only-not-a-secret';
const recipe = 'amends "dill:schema@0.45.0"\n\nname = "web"\n';
let dir, bare, work, brine, page;

const git = (at, ...args) => execFileSync('git', ['-C', at, '-c', 'user.name=t', '-c', 'user.email=t@example.invalid', '-c', 'commit.gpgsign=false', ...args]).toString().trim();

function others(files) {
  git(work, 'pull', '-q', '--ff-only', 'origin', 'main');
  for (const [name, content] of Object.entries(files)) {
    fs.mkdirSync(path.dirname(path.join(work, name)), { recursive: true });
    fs.writeFileSync(path.join(work, name), content);
  }
  git(work, 'add', '-A');
  git(work, 'commit', '-qm', 'theirs');
  git(work, 'push', '-q', 'origin', 'main');
}

test.describe.configure({ mode: 'serial' });

test.beforeAll(async ({ browser }) => {
  test.setTimeout(180000);
  // Brine refuses a data folder behind a symlink, as macOS's temporary folder is.
  dir = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'brine-change-')));
  bare = path.join(dir, 'homelab.git');
  work = path.join(dir, 'work');
  fs.mkdirSync(work);
  git(work, 'init', '-q', '-b', 'main');
  fs.mkdirSync(path.join(work, 'web'));
  fs.writeFileSync(path.join(work, 'web/compose.pkl'), recipe);
  fs.writeFileSync(path.join(work, 'web/ports.pkl'), 'http = 80\n');
  fs.writeFileSync(path.join(work, 'web/prometheus.yml'), 'scrape_interval: 15s\n');
  git(work, 'add', '-A');
  git(work, 'commit', '-qm', 'first');
  execFileSync('git', ['clone', '-q', '--bare', work, bare]);
  git(work, 'remote', 'add', 'origin', bare);
  const bin = path.join(dir, 'brine');
  execFileSync('go', ['build', '-o', bin, './cmd/brine'], { cwd: root, stdio: 'inherit' });
  brine = spawn(bin, ['--auth-password', password, '--port', String(testPort(101)), '--data-dir', path.join(dir, 'data'), '--secrets-dir', path.join(dir, 'secrets'), '--engine-socket', `unix://${dir}/no-engine.sock`], { stdio: 'ignore' });
  await expect.poll(() => fetch(base + '/api/health').then(r => r.ok, () => false), { timeout: 30000 }).toBe(true);
  page = await browser.newPage({ viewport: { width: 1440, height: 1000 } });
  await page.goto(`${base}/login?next=%2Frepositories`);
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill(password);
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL('**/repositories');
});

test.afterAll(async () => {
  await page?.close();
  brine?.kill('SIGTERM');
  if (dir) fs.rmSync(dir, { recursive: true, force: true });
});

async function fits(name) {
  for (const theme of ['light', 'dark']) {
    for (const width of [1440, 390]) {
      await page.setViewportSize({ width, height: 1000 });
      await page.evaluate(value => { localStorage.setItem('theme', value); document.documentElement.dataset.theme = value; }, theme);
      expect(await page.evaluate(() => document.documentElement.scrollWidth), `${name} ${theme} ${width}`).toBeLessThanOrEqual(width);
      await page.screenshot({ path: test.info().outputPath(`${name}-${theme}-${width}.png`), fullPage: true });
    }
  }
  await page.setViewportSize({ width: 1440, height: 1000 });
}

// type adds a line at the end of the open file, and saves by keyboard.
async function type(text) {
  await page.locator('.cm-content').focus();
  await page.keyboard.press('ControlOrMeta+End');
  await page.keyboard.type(text);
  await page.keyboard.press('ControlOrMeta+s');
  await page.waitForURL(base + stackPath('web'));
}

test('the setting is off until the owner turns it on, by keyboard', async () => {
  await page.getByLabel('Address').fill(bare);
  await page.getByLabel('Address').press('Enter');
  await expect(page).toHaveURL(base + '/repositories/homelab');
  await page.getByRole('checkbox', { name: 'web', exact: true }).check();
  await page.getByRole('button', { name: 'Add ticked' }).click();
  await expect(page.getByRole('link', { name: 'web', exact: true })).toBeVisible();
  await page.goto(base + `${stackPath('web')}/edit`);
  await expect(page.getByRole('button', { name: 'Save' })).toHaveCount(0);

  await page.goto(base + '/repositories/homelab');
  const allow = page.getByRole('checkbox', { name: 'Allow changes from Brine' });
  await expect(allow).not.toBeChecked();
  await expect(allow).toHaveAccessibleDescription(/needs write access/);
  await allow.focus();
  await page.keyboard.press('Space');
  await page.keyboard.press('Tab');
  await page.keyboard.press('Enter');
  await expect(page.getByText('Saved', { exact: true })).toBeVisible();
  await fits('setting');
});

test('what is typed waits as a pending change', async () => {
  await page.goto(base + `${stackPath('web')}/edit`);
  await expect(page.getByRole('button', { name: 'Set as entrypoint' })).toHaveCount(0);
  await type('\n// mine\n');
  const news = page.locator('#stack-change');
  await expect(news).toContainText('Change not pushed');
  await expect(page.locator('#stack-source')).not.toContainText('// mine');
  await fits('stack');
  await page.goto(base + `${stackPath('web')}/edit`);
  await expect(page.locator('.cm-content')).toContainText('// mine');
  await page.getByRole('button', { name: 'Add file' }).click();
  await page.getByRole('textbox', { name: 'Name' }).fill('extra.pkl');
  await page.keyboard.press('Enter');
  await page.waitForURL('**/edit?file=extra.pkl');
  await type('extra = 1\n');
  expect(git(bare, 'rev-list', '--count', 'main')).toBe('1');
});

test('the change is reviewed and pushed by keyboard', async () => {
  await page.locator('#stack-change').getByRole('link', { name: 'Review' }).press('Enter');
  await page.waitForURL(`**${stackPath('web')}/change`);
  await expect(page.getByRole('heading', { name: 'Change to web' })).toBeVisible();
  await expect(page.locator('.ui-statusline')).toContainText('Typed by admin ');
  await expect(page.getByLabel('Difference in web/compose.pkl')).toContainText('+ // mine');
  await expect(page.getByRole('heading', { name: 'web/extra.pkl new file' })).toBeVisible();
  const message = page.getByLabel('Message');
  await expect(message).toHaveValue('Update web from Brine');
  await expect(message).toHaveAccessibleDescription(/pushed to main of homelab.*Nothing is deployed/);
  await fits('review');
  await message.fill('Add mine');
  await page.keyboard.press('Tab');
  await expect(page.getByRole('button', { name: 'Push' })).toBeFocused();
  await page.keyboard.press('Enter');
  await page.waitForURL(base + stackPath('web'));
  await expect(page.locator('#stack-change')).toHaveCount(0);
  await expect(page.locator('#stack-source')).toContainText('// mine');
  expect(git(bare, 'log', '-1', '--format=%s', 'main')).toBe('Add mine');
  expect(git(bare, 'diff-tree', '-r', '--name-only', '--no-commit-id', 'main')).toBe('web/compose.pkl\nweb/extra.pkl');
});

test('a conflict is shown and changes nothing', async () => {
  await page.goto(base + `${stackPath('web')}/edit?file=ports.pkl`);
  await type('https = 443\n');
  others({ 'web/ports.pkl': 'http = 8080\n' });
  const head = git(bare, 'rev-parse', 'main');
  await page.goto(base + `${stackPath('web')}/change`);
  await expect(page.locator('#change-conflict')).toContainText('The repository changed the same files');
  await expect(page.getByRole('button', { name: 'Push' })).toHaveCount(0);
  await expect(page.getByLabel('Difference in web/ports.pkl')).toContainText('- http = 8080');
  await fits('conflict');
  expect(git(bare, 'rev-parse', 'main')).toBe(head);
  await page.getByRole('button', { name: 'Keep mine' }).press('Enter');
  await expect(page.getByRole('button', { name: 'Push' })).toBeVisible();
});

test('a refused push says why, and an unknown one is settled by asking', async () => {
  const hook = path.join(bare, 'hooks/pre-receive');
  fs.writeFileSync(hook, '#!/bin/sh\nexit 1\n', { mode: 0o700 });
  await page.getByRole('button', { name: 'Push' }).click();
  await expect(page.locator('#change-result')).toContainText('The remote refused the push');
  await fits('refused');
  fs.rmSync(hook);

  // As Brine leaves it when it ends between the commit and the push.
  const stacks = path.join(dir, 'data/stacks');
  const id = fs.readdirSync(stacks).find(folder => JSON.parse(fs.readFileSync(path.join(stacks, folder, 'meta.json'))).name === 'web');
  const kept = path.join(dir, 'data/repositories/homelab/changes', `${id}.json`);
  const leave = as => fs.writeFileSync(kept, JSON.stringify({ ...JSON.parse(fs.readFileSync(kept)), sent: 'c'.repeat(40), ...as }));
  leave({ taken: true });
  await page.reload();
  await expect(page.locator('#change-unknown')).toContainText('The change is pushed');
  leave({ taken: false });
  await page.reload();
  await expect(page.locator('#change-unknown')).toContainText('Whether the push arrived is not known');
  await expect(page.getByRole('button', { name: 'Push' })).toHaveCount(0);
  await fits('unknown');
  await page.getByRole('button', { name: 'Check now' }).press('Enter');
  await expect(page.getByText('The last push did not arrive')).toBeVisible();
  await page.getByRole('button', { name: 'Push' }).click();
  await page.waitForURL(base + stackPath('web'));
  expect(git(bare, 'show', 'main:web/ports.pkl')).toBe('http = 80\nhttps = 443');
});

test('a change is discarded', async () => {
  await page.goto(base + `${stackPath('web')}/edit`);
  await type('// not wanted\n');
  await page.goto(base + `${stackPath('web')}/change`);
  await page.getByRole('button', { name: 'Discard' }).press('Enter');
  await page.locator('#confirm-modal').getByRole('button', { name: 'Discard change' }).press('Enter');
  await page.waitForURL(base + stackPath('web'));
  await expect(page.locator('#stack-change')).toHaveCount(0);
});

test('plain files are edited, added, reviewed and pushed', async () => {
  await page.goto(base + `${stackPath('web')}/edit`);
  await page.locator('a.nf-tab[href$="file=prometheus.yml"]').press('Enter');
  await page.waitForURL('**/edit?file=prometheus.yml');
  await expect(page.locator('#validate-btn, #fmt-btn, [data-blocks-button]')).toHaveCount(0);
  // Coloured by its name: the classes are CodeMirror's own.
  await expect(page.locator('.cm-line span[class^="ͼ"]').first()).toBeVisible();
  await fits('plain-edit');
  await type('evaluation_interval: 30s\n');
  await page.goto(base + `${stackPath('web')}/edit`);
  await page.locator('[data-dialog-open="new-file-modal"]').press('Enter');
  await page.locator('#new-file-name').fill('rules/disk.yml');
  await page.keyboard.press('Enter');
  await page.waitForURL('**/edit?file=rules%2Fdisk.yml');
  await type('disk: 90');
  await page.locator('[data-stack-tab="Compose"]').click();
  await expect(page.locator('.pk-tab[data-file="rules/disk.yml"]')).toBeVisible();
  await fits('plain-compose');
  // On a phone the files have a row of their own, so more than the first is seen.
  await page.setViewportSize({ width: 390, height: 844 });
  const second = await page.locator('#stack-source .pk-tab').nth(1).boundingBox();
  expect(second.x + 40).toBeLessThan(390);
  expect((await page.locator('#compose-validate').boundingBox()).y).toBeGreaterThanOrEqual(second.y + second.height);
  await page.setViewportSize({ width: 1440, height: 1000 });
  await page.locator('[data-stack-tab="Overview"]').click();
  await page.locator('#stack-change a[href$="/change"]').press('Enter');
  await page.waitForURL(`**${stackPath('web')}/change`);
  await fits('plain-review');
  await page.locator('#change-push button[type="submit"]').press('Enter');
  await page.waitForURL(base + stackPath('web'));
  await expect(page.locator('#stack-change')).toHaveCount(0);
  expect(git(bare, 'show', 'main:web/prometheus.yml')).toBe('scrape_interval: 15s\nevaluation_interval: 30s');
  expect(git(bare, 'show', 'main:web/rules/disk.yml')).toBe('disk: 90');
});
