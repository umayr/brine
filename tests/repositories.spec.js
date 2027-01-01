const { test, expect } = require('@playwright/test');
const { spawn, execFileSync } = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { testPort, testURL } = require('./helpers/ports.cjs');
const { stackPath } = require('./helpers/stack.cjs');

// A real Brine, without sign-in or an engine, over a repository made here.
const root = path.resolve(__dirname, '..');
const base = testURL(119);
const recipe = 'amends "dill:schema@0.45.0"\n\nname = "web"\n';
let dir, origin, brine;

function git(...args) {
  execFileSync('git', ['-C', origin, '-c', 'user.name=t', '-c', 'user.email=t@example.invalid', '-c', 'commit.gpgsign=false', ...args]);
}

function commit(files) {
  for (const [name, content] of Object.entries(files)) {
    fs.mkdirSync(path.dirname(path.join(origin, name)), { recursive: true });
    if (content === null) fs.rmSync(path.join(origin, name), { recursive: true });
    else fs.writeFileSync(path.join(origin, name), content);
  }
  git('add', '-A');
  git('commit', '-qm', 'change');
}

test.describe.configure({ mode: 'serial' });

test.beforeAll(async () => {
  test.setTimeout(180000);
  dir = fs.mkdtempSync(path.join(os.tmpdir(), 'brine-repositories-'));
  origin = path.join(dir, 'homelab');
  fs.mkdirSync(origin);
  git('init', '-q', '-b', 'main');
  commit({ 'apps/web/compose.pkl': recipe, 'apps/a-folder-with-a-rather-long-name-indeed/main.pkl': recipe });
  const bin = path.join(dir, 'brine');
  execFileSync('go', ['build', '-o', bin, './cmd/brine'], { cwd: root, stdio: 'inherit' });
  brine = spawn(bin, ['--no-auth', '--port', String(testPort(119)), '--data-dir', path.join(dir, 'data'), '--secrets-dir', path.join(dir, 'secrets'), '--engine-socket', `unix://${dir}/no-engine.sock`], { stdio: 'ignore' });
  await expect.poll(() => fetch(base + '/api/health').then(r => r.ok, () => false), { timeout: 30000 }).toBe(true);
});

test.afterAll(() => {
  brine?.kill('SIGTERM');
  if (dir) fs.rmSync(dir, { recursive: true, force: true });
});

async function fits(page) {
  expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
}

test('connect a repository and add its stacks by keyboard', async ({ page }) => {
  await page.goto(base + '/stacks/new?source=git');
  await page.goto(base + '/repositories');
  await page.getByLabel('Address').fill(origin);
  await page.getByLabel('Address').press('Enter');
  await expect(page).toHaveURL(base + '/repositories/homelab');

  const table = page.getByRole('table', { name: 'Folders' });
  await expect(table.getByRole('row')).toHaveCount(3);
  await expect(page.getByLabel('Name for apps/web')).toHaveValue('web');
  await table.getByRole('checkbox', { name: 'apps/web' }).focus();
  await page.keyboard.press('Space');
  await page.getByRole('button', { name: 'Add ticked' }).press('Enter');
  await expect(table.getByRole('link', { name: 'web', exact: true })).toBeVisible();
  await expect(table.getByText('added', { exact: true })).toBeVisible();

  commit({ 'apps/web': null });
  await page.getByRole('button', { name: 'Check now' }).press('Enter');
  await expect(table.getByText('gone', { exact: true })).toBeVisible();
  await page.getByRole('link', { name: 'web', exact: true }).click();
  await page.getByRole('tab', { name: 'Compose' }).click();
  await expect(page.locator('#git-sync-state')).toContainText('no longer has this stack');
  await page.screenshot({ path: test.info().outputPath('stack-gone.png'), fullPage: true });
});

test('another address is reviewed and then changed, by keyboard', async ({ page }, info) => {
  commit({ 'apps/web/compose.pkl': recipe });
  await page.goto(base + '/repositories/homelab');
  await page.getByRole('button', { name: 'Check now' }).click();
  await expect(page.getByRole('table', { name: 'Folders' }).getByText('gone', { exact: true })).toHaveCount(0);

  const moved = path.join(dir, 'moved', 'homelab');
  execFileSync('git', ['clone', '-q', origin, moved]);
  origin = moved;
  commit({ 'apps/web/compose.pkl': recipe + '// at the new address\n', 'apps/new/compose.pkl': recipe });

  const place = page.getByRole('region', { name: 'Address' });
  const review = async words => {
    await place.getByLabel('Address', { exact: true }).fill(moved);
    await place.getByLabel('Address', { exact: true }).press('Enter');
    await expect(place.getByRole('region', { name: 'web' })).toContainText(words);
    await expect(place.locator('.repo-place')).not.toHaveClass(/htmx-added/); // its form works from then on
  };
  await review('at the new address');
  await expect(place).toContainText('Nothing has changed yet');
  await expect(place).toContainText('apps/new');
  await expect(place.getByRole('region', { name: 'web' })).toContainText('Held until you apply its plan');
  for (const [width, theme] of [[1440, 'light'], [1440, 'dark'], [390, 'light'], [390, 'dark']]) {
    await page.emulateMedia({ colorScheme: theme });
    await page.setViewportSize({ width, height: 900 });
    await fits(page);
    await page.screenshot({ path: info.outputPath(`place-${width}-${theme}.png`), fullPage: true });
  }
  // What was reviewed is what is changed.
  commit({ 'apps/web/compose.pkl': recipe + '// at the new address, later\n' });
  await place.getByRole('button', { name: 'Change', exact: true }).press('Enter');
  await expect(place.locator('#repo-place-result')).toContainText('look again');
  await review('at the new address, later');
  await place.getByRole('button', { name: 'Change', exact: true }).focus();
  await page.keyboard.press('Enter');
  await expect(page.locator('.ui-meta')).toContainText(moved);

  await place.getByLabel('Poll interval').fill('7m');
  await place.getByLabel('Poll interval').press('Enter');
  await expect(page.locator('.ui-meta')).toContainText('7 min');

  await place.getByLabel('Address', { exact: true }).fill('https://user:synthetic@example.invalid/x.git');
  await place.getByLabel('Address', { exact: true }).press('Enter');
  await expect(place.locator('#repo-place-review')).toContainText('password');
  await page.goto(base + stackPath('web'));
  await page.screenshot({ path: info.outputPath('stack-moved.png'), fullPage: true });
});

for (const theme of ['light', 'dark']) {
  test(`the repository pages fit a phone, ${theme}`, async ({ page }, info) => {
    await page.emulateMedia({ colorScheme: theme });
    await page.setViewportSize({ width: 390, height: 844 });
    for (const at of ['/repositories', '/repositories/homelab']) {
      await page.goto(base + at);
      await fits(page);
      expect(await page.locator('.ui-table-cards td, .ui-meta > span').evaluateAll(all => all.every(td => td.getBoundingClientRect().right <= innerWidth && td.scrollWidth <= td.clientWidth + 1))).toBe(true);
      await page.screenshot({ path: info.outputPath(`phone${at.replaceAll('/', '-')}-${theme}.png`), fullPage: true });
    }
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.screenshot({ path: info.outputPath(`desk-${theme}.png`), fullPage: true });
  });
}

test('a workspace stack is switched after its difference is shown', async ({ page }, info) => {
  commit({ 'apps/notes/compose.pkl': recipe + '// from the repository\n' });
  const made = await page.request.post(base + '/api/stacks', { data: { name: 'notes', pkl_content: recipe } });
  expect(made.ok()).toBeTruthy();
  await page.goto(base + '/repositories/homelab');
  await page.getByRole('button', { name: 'Check now' }).click();
  await page.getByLabel('Stack', { exact: true }).selectOption('notes');
  await page.getByLabel('Folder', { exact: true }).selectOption('apps/notes');
  await page.getByRole('button', { name: 'Show difference' }).press('Enter');
  await expect(page.locator('#repo-switch-review')).toContainText('from the repository');
  await page.setViewportSize({ width: 390, height: 844 });
  await fits(page);
  await page.screenshot({ path: info.outputPath('phone-switch.png'), fullPage: true });
  await page.getByRole('button', { name: 'Switch to the repository' }).press('Enter');
  await expect(page).toHaveURL(base + stackPath('notes'));
  await page.getByRole('tab', { name: 'Compose' }).click();
  await expect(page.locator('#panel-Compose').getByRole('link', { name: /homelab/ })).toBeVisible();
});
