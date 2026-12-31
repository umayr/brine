const { test, expect } = require('@playwright/test');
const { spawn, execFileSync } = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { testPort, testURL } = require('./helpers/ports.cjs');

// A real Brine started with no option that switches a feature on or off.
const base = testURL(292);
const password = 'fixture-only-not-a-secret';
test.use({ actionTimeout: 8000, navigationTimeout: 15000 });
// The console of Brine's own host is on that host's page.
const pages = { webhooks: '/settings/webhooks', 'metrics-history': '/settings/metrics-history', backup: '/settings/backup', metrics: '/settings/general', console: '/hosts/local', 'clone-with-git': '/settings/git' };
// The change of each that asks for the password.
const asks = { webhooks: false, backup: false, metrics: true, console: true, 'clone-with-git': true };

let dir, bin, brine;

async function start() {
  brine = spawn(bin, ['--port', String(testPort(292)), '--data-dir', path.join(dir, 'data'), '--secrets-dir', path.join(dir, 'secrets'),
    '--engine-socket', `unix://${dir}/no-engine.sock`], { stdio: ['ignore', 'ignore', 'inherit'], env: { ...process.env, BRINE_AUTH_PASSWORD: password } });
  await expect.poll(() => fetch(base + '/api/health').then(r => r.ok, () => false), { timeout: 30000 }).toBe(true);
}

async function stop() {
  if (!brine || brine.exitCode !== null) return;
  const gone = new Promise(resolve => brine.once('exit', resolve));
  brine.kill('SIGTERM');
  await gone;
}

async function signIn(page) {
  await page.goto(`${base}/login`);
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill(password);
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL(url => !url.pathname.startsWith('/login'));
}

const box = (page, name) => page.locator(`#switch-${name}`);
const secret = (page, name) => page.locator(`#switch-${name}-password`);

// turn sets a switch with the keyboard alone.
async function turn(page, name, on) {
  await page.goto(base + pages[name]);
  await expect(box(page, name)).toBeChecked({ checked: !on });
  if (name in asks) await expect(secret(page, name)).toBeHidden();
  await box(page, name).focus();
  await page.keyboard.press('Space');
  if (name in asks) {
    if (asks[name] === on) {
      await expect(secret(page, name)).toBeVisible();
      await secret(page, name).focus();
      await page.keyboard.type(password);
    } else {
      await expect(secret(page, name)).toBeHidden();
    }
  }
  await page.locator('form.set-switch').filter({ has: box(page, name) }).locator('button[type="submit"]').focus();
  await page.keyboard.press('Enter');
  await page.waitForURL(`**${pages[name]}?saved=${name}`);
  await expect(box(page, name)).toBeChecked({ checked: on });
  await expect(page.locator('main')).toContainText('Saved.');
}

test.beforeAll(async () => {
  test.setTimeout(180000);
  // Without links: Brine keeps no sign-in behind one.
  dir = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'brine-switches-')));
  bin = path.join(dir, 'brine');
  execFileSync('go', ['build', '-o', bin, './cmd/brine'], { cwd: path.resolve(__dirname, '..'), stdio: 'inherit' });
});

test.afterAll(async () => {
  await stop();
  if (dir) fs.rmSync(dir, { recursive: true, force: true });
});

test('each feature is switched off and on at once, and stays so', async ({ page }) => {
  test.setTimeout(120000);
  await start();
  await signIn(page);
  // The status of an address for this session, or none for the metrics page.
  const status = address => page.request.get(base + address).then(r => r.status());

  // Webhooks, history and backup are on from the start.
  await turn(page, 'webhooks', false);
  // Alerts and schedules have nothing to do with the switch.
  await expect(page.locator('#hooks-view')).toBeVisible();
  await page.goto(`${base}/settings/alerts`);
  await expect(page.locator('form[hx-post="/settings/alerts"]')).toHaveCount(1);
  await page.goto(`${base}/settings/reliability`);
  await expect(page.locator('#rel-start')).toBeEnabled();
  await turn(page, 'webhooks', true);
  await expect(page.locator('#hooks-view')).toBeVisible();

  await page.goto(`${base}/settings/metrics-history`);
  await expect(page.locator('#metrics-history-keep')).toHaveCount(1);
  await turn(page, 'metrics-history', false);
  await expect(page.locator('#metrics-history-keep')).toHaveCount(0);
  await expect(page.locator('#metrics-history-size')).toBeVisible();
  await turn(page, 'metrics-history', true);
  await expect(page.locator('#metrics-history-stopped')).toHaveCount(0);

  const now = page.getByRole('button', { name: 'Backup', exact: true });
  await page.goto(`${base}/settings/backup`);
  await expect(page.locator('main')).toContainText("On the same disk as Brine's data.");
  await expect(page.locator('.ui-rows')).toContainText('Every day');
  await expect(page.locator('.ui-rows')).toContainText('7 snapshots');
  // The first is taken at the start.
  await expect(async () => {
    await page.reload();
    await expect(page.locator('tbody tr')).not.toHaveCount(0, { timeout: 500 });
  }).toPass();
  await turn(page, 'backup', false);
  await expect(now).toHaveCount(0);
  await expect(page.locator('tbody tr')).not.toHaveCount(0);
  await turn(page, 'backup', true);
  await expect(now).toBeVisible();

  // The schedule: less often asks for the password, more often does not.
  await page.locator('[aria-controls="backup-schedule"]').press('Enter');
  await page.locator('#backup-every').selectOption({ label: 'Every 7 days' });
  await page.locator('#backup-keep').fill('3');
  await secret(page, 'backup').fill(password);
  await page.locator('#backup-keep').press('Enter');
  await page.waitForURL('**?saved=backup');
  await expect(page.locator('.ui-rows')).toContainText('Every 7 days');
  await expect(page.locator('.ui-rows')).toContainText('3 snapshots');

  expect(await status('/metrics')).toBe(404);
  await turn(page, 'metrics', true);
  expect(await status('/metrics')).toBe(200);
  await turn(page, 'metrics', false);
  expect(await status('/metrics')).toBe(404);

  await turn(page, 'console', true);
  await turn(page, 'console', false);

  // The address is shown only while on, and a session is no login to it.
  const clone = '/git/local/media.git/info/refs?service=git-upload-pack';
  expect(await status(clone)).toBe(404);
  await turn(page, 'clone-with-git', true);
  await expect(page.locator('#git-clone-how')).toContainText(`git clone ${base}/git/HOST/STACK.git`);
  await expect(page.locator('#git-clone-how a')).toHaveAttribute('href', '/settings/tokens');
  expect(await status(clone)).toBe(401);
  await turn(page, 'clone-with-git', false);
  await expect(page.locator('#git-clone-how')).toHaveCount(0);
  expect(await status(clone)).toBe(404);

  // Each away from its default, then a restart.
  for (const [name, on] of [['webhooks', false], ['metrics-history', false], ['backup', false], ['metrics', true], ['console', true], ['clone-with-git', true]]) {
    await turn(page, name, on);
  }
  // An open page asks again every few seconds, and after the restart its old
  // session is refused: it then leaves for the sign-in by itself, which can cut
  // off the test's own way there.
  await page.goto('about:blank');
  await stop();
  await start();
  await signIn(page);
  for (const [name, on] of [['webhooks', false], ['metrics-history', false], ['backup', false], ['metrics', true], ['console', true], ['clone-with-git', true]]) {
    await page.goto(base + pages[name]);
    await expect(box(page, name)).toBeChecked({ checked: on });
  }
  expect(await status('/metrics')).toBe(200);

  // Narrow, in both themes, nothing is cut off at the side.
  await page.setViewportSize({ width: 390, height: 800 });
  for (const scheme of ['light', 'dark']) {
    await page.emulateMedia({ colorScheme: scheme });
    for (const name of ['general', 'git', 'webhooks', 'metrics-history', 'backup', 'alerts', 'reliability', 'hosts/local']) {
      await page.goto(`${base}/${name.includes('/') ? '' : 'settings/'}${name}`);
      expect(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth), `${name}, ${scheme}`).toBeLessThanOrEqual(0);
      if (process.env.BRINE_SWITCH_SHOTS) await page.screenshot({ path: path.join(process.env.BRINE_SWITCH_SHOTS, `${name.replace('/', '-')}-${scheme}.png`), fullPage: true });
    }
  }
});
