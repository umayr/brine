const { test, expect } = require('@playwright/test');
const { spawn, execFileSync } = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { testPort, testURL } = require('./helpers/ports.cjs');

// A real Brine, started with a settings file and then with its own export.
const base = testURL(290);
const password = 'fixture-only-not-a-secret';
const written = `amends "brine:settings"

updates {
  waitDays = 5
}

networks {
  range = "10.200.0.0/16"
}

groups {
  ["home"] {
    "local/alpha"
  }
}
`;

let dir, bin, brine;

async function start(settings) {
  brine = spawn(bin, ['--settings', settings, '--port', String(testPort(290)), '--data-dir', path.join(dir, 'data'),
    '--secrets-dir', path.join(dir, 'secrets'), '--engine-socket', `unix://${dir}/no-engine.sock`],
  { stdio: ['ignore', 'ignore', 'inherit'], env: { ...process.env, BRINE_AUTH_PASSWORD: password } });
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

test.beforeAll(async () => {
  test.setTimeout(180000);
  // Without links: Brine keeps no sign-in behind one.
  dir = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'brine-settings-file-')));
  bin = path.join(dir, 'brine');
  execFileSync('go', ['build', '-o', bin, './cmd/brine'], { cwd: path.resolve(__dirname, '..'), stdio: 'inherit' });
});

test.afterAll(async () => {
  await stop();
  if (dir) fs.rmSync(dir, { recursive: true, force: true });
});

test('what the file sets is marked and refused, and the export starts Brine', async ({ page }) => {
  test.setTimeout(120000);
  const file = path.join(dir, 'brine.pkl');
  fs.writeFileSync(file, written);
  await start(file);
  await signIn(page);

  const refused = async (address, form) => {
    const csrf = await page.locator('meta[name="csrf-token"]').getAttribute('content');
    const answer = await page.request.post(base + address, { form, headers: { 'X-CSRF-Token': csrf } });
    expect(await answer.text()).toContain('Set by');
  };

  await page.goto(`${base}/settings/updates`);
  await expect(page.locator('#wait-days')).toBeDisabled();
  await expect(page.locator('#wait-days')).toHaveValue('5');
  await expect(page.locator('[data-by-file]')).toHaveCount(1);
  await refused('/settings/updates', { days: '9' });
  // What the file does not name is still saved here.
  await page.locator('#image-updates').uncheck();
  await page.locator('.ui-save button').click();
  await expect(page.locator('#updates-result')).not.toBeEmpty();
  await page.reload();
  await expect(page.locator('#image-updates')).not.toBeChecked();

  await page.goto(`${base}/settings/general`);
  await expect(page.locator('#network-range')).toBeDisabled();
  await expect(page.locator('#network-range')).toHaveValue('10.200.0.0/16');
  await refused('/settings/general/network-range', { range: '10.9.0.0/16' });

  await page.goto(`${base}/settings/groups`);
  const group = page.locator('.group-card').filter({ has: page.locator('[data-by-file]') });
  await expect(group).toHaveCount(1);
  await expect(group.locator('form')).toHaveCount(0);
  await page.locator('#group-new-name').fill('mine');
  await page.locator('#group-new-result').locator('xpath=ancestor::form').locator('button[type="submit"]').click();
  await expect(page.locator('.group-card')).toHaveCount(2);

  await page.goto(`${base}/settings/general`);
  const [download] = await Promise.all([page.waitForEvent('download'), page.locator('#settings-export').click()]);
  const exported = path.join(dir, 'exported.pkl');
  await download.saveAs(exported);
  const text = fs.readFileSync(exported, 'utf8');
  for (const line of ['check = false', 'waitDays = 5', 'range = "10.200.0.0/16"', '["home"] {', '"local/alpha"','["mine"] {}']) {
    expect(text).toContain(line);
  }
  expect(text).not.toContain(password);

  // An open page goes to the sign-in page by itself once Brine is back, in the way of the test's own visit.
  await page.goto('about:blank');
  await stop();
  await start(exported);
  await signIn(page);
  await page.goto(`${base}/settings/updates`);
  await expect(page.locator('#image-updates')).toBeDisabled();
  await expect(page.locator('#image-updates')).not.toBeChecked();
  await expect(page.locator('#wait-days')).toHaveValue('5');
});
