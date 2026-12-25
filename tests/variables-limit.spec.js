const { test, expect } = require('@playwright/test');
const { spawn, execFileSync } = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { testPort, testURL } = require('./helpers/ports.cjs');

// A real Brine, without sign-in or an engine, whose variables are nearly full.
const root = path.resolve(__dirname, '..');
const base = testURL(121);
let dir, brine;

test.beforeAll(async () => {
  test.setTimeout(180000);
  dir = fs.mkdtempSync(path.join(os.tmpdir(), 'brine-variables-'));
  const variables = path.join(dir, 'data', 'config-variables');
  fs.mkdirSync(variables, { recursive: true, mode: 0o700 });
  const stacks = {};
  for (let i = 0; i < 509; i++) stacks[`stack-${i}`] = { created_at: '2026-12-01T00:00:00Z', values: { NOTE: 'x'.repeat(16384) } };
  fs.writeFileSync(path.join(variables, 'variables.json'), JSON.stringify({ global: {}, stacks }), { mode: 0o600 });
  const bin = path.join(dir, 'brine');
  execFileSync('go', ['build', '-o', bin, './cmd/brine'], { cwd: root, stdio: 'inherit' });
  brine = spawn(bin, ['--no-auth', '--port', String(testPort(121)), '--data-dir', path.join(dir, 'data'), '--secrets-dir', path.join(dir, 'secrets'), '--engine-socket', `unix://${dir}/no-engine.sock`], { stdio: 'ignore' });
  await expect.poll(() => fetch(base + '/api/health').then(r => r.ok, () => false), { timeout: 30000 }).toBe(true);
});

test.afterAll(() => {
  brine?.kill('SIGTERM');
  if (dir) fs.rmSync(dir, { recursive: true, force: true });
});

test('a save past the limit of all variables says what the limit is', async ({ page }) => {
  await page.goto(base + '/variables');
  const add = async (name, value) => {
    const form = page.locator('form.set-var-add');
    await form.locator('[name=name]').fill(name);
    await form.locator('[name=value]').fill(value);
    await form.getByRole('button', { name: 'Add variable' }).click();
  };
  await add('DOMAIN', 'example.test');
  await expect(page.getByText('BRINE_VAR_DOMAIN', { exact: true })).toBeVisible();
  await add('NOTE', 'x'.repeat(16384));
  await expect(page.getByRole('alert')).toContainText('the variables of all stacks together can take 8 MiB; remove or shorten some first');
  await expect(page.getByText('BRINE_VAR_NOTE', { exact: true })).toHaveCount(0);
});
