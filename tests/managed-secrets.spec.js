const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

const base = process.env.BRINE_MANAGED_SECRETS_BASE_URL;
test.skip(!base, 'Requires the managed secrets fixture');

const setApiToken = '[data-set-secret="api-token"]';

async function open(page) {
  await page.goto(`${base}/login`);
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL((url) => !url.pathname.startsWith('/login'));
  await page.goto(`${base}${stackPath('homepage')}?tab=variables`);
  const panel = page.getByRole('region', { name: 'Secrets', exact: true });
  await panel.scrollIntoViewIfNeeded();
  await expect(panel.getByText('db-password', { exact: true })).toBeVisible();
  return panel;
}

for (const theme of ['light', 'dark']) {
  for (const [size, viewport] of [['desktop', { width: 1280, height: 900 }], ['mobile', { width: 390, height: 844 }]]) {
    test(`secrets panel reads and fits in ${theme} on ${size}`, async ({ page }, info) => {
      await page.setViewportSize(viewport);
      await page.emulateMedia({ colorScheme: theme });
      const panel = await open(page);
      await page.evaluate((mode) => window.setBrineTheme(mode), theme);
      await expect(panel.getByText('Managed by Brine · vault')).toBeVisible();
      await expect(panel.getByText('Not set', { exact: true })).toBeVisible();
      await expect(panel.getByText('missing', { exact: true })).toBeVisible();
      const ways = await Promise.all([panel.locator(setApiToken), panel.getByLabel('Bind api-token to a provider')].map((button) => button.boundingBox()));
      expect(ways[1].y).toBe(ways[0].y);
      await panel.screenshot({ path: info.outputPath(`secrets-closed-${theme}-${size}.png`) });
      await panel.getByText('Bind another name').click();
      await panel.getByLabel('Bind api-token to a provider').click();
      await expect(panel.getByRole('button', { name: 'Save binding' })).toHaveCount(2);
      await expect(panel.getByRole('button', { name: 'Save binding' }).first()).toBeVisible();
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
      await panel.locator(setApiToken).click();
      await expect(panel.getByLabel('Value of api-token')).toBeVisible();
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
      await panel.screenshot({ path: info.outputPath(`secrets-${theme}-${size}.png`) });
    });
  }
}

test('a binding can be added and removed', async ({ page }) => {
  const panel = await open(page);
  // A granted secret is bound from its own row, its name already filled in.
  await panel.getByLabel('Bind api-token to a provider').focus();
  await page.keyboard.press('Enter');
  const form = panel.locator('form[data-binding-form]').filter({ visible: true });
  await expect(form.getByLabel('Secret name')).toHaveCount(0);
  await form.getByLabel('Connection').selectOption('infisical');
  // The folder starts as the connection's own, else the root.
  await expect(form.getByLabel('Infisical folder')).toHaveValue('/');
  await form.getByLabel('Infisical key').fill('API_TOKEN');
  await form.getByRole('button', { name: 'Save binding' }).click();
  // The panel loads when it scrolls into view, which the redirect does not do.
  await panel.scrollIntoViewIfNeeded();
  await panel.getByRole('button', { name: 'api-token', exact: true }).press('Enter');
  await expect(panel.getByText('Infisical · / / API_TOKEN · current version')).toBeVisible();
  await panel.getByRole('button', { name: 'Remove binding for api-token' }).click();
  await panel.scrollIntoViewIfNeeded();
  await expect(panel.getByText('Not set', { exact: true })).toBeVisible();
});

test('a value is typed, hidden, saved as typed and removed, by keyboard alone', async ({ page }, info) => {
  const panel = await open(page);
  const open_ = panel.locator(setApiToken);
  await expect(open_).toHaveText('Set');
  await expect(open_).toHaveAccessibleName('Set api-token');
  await open_.focus();
  await page.keyboard.press('Enter');
  const field = panel.getByLabel('Value of api-token');
  // Hidden until asked, and out of password managers' way.
  await expect(field).toHaveCSS('-webkit-text-security', 'disc');
  await expect(field).toHaveAttribute('autocomplete', 'off');
  await expect(field).toHaveAttribute('data-1p-ignore', '');
  await expect(panel.getByText('crosses the network unencrypted').first()).toBeHidden();
  await page.keyboard.press('Tab');
  await expect(field).toBeFocused();
  await page.keyboard.type('  first line');
  await page.keyboard.press('Shift+Enter');
  await page.keyboard.type('second ');
  await page.keyboard.press('Tab');
  await page.keyboard.press('Space');
  await expect(field).toHaveCSS('-webkit-text-security', 'none');
  await page.keyboard.press('Tab');
  await expect(panel.getByRole('button', { name: 'Save value' })).toBeFocused();
  const sent = page.waitForRequest((request) => request.url().endsWith('/managed-secrets/typed'));
  await page.keyboard.press('Enter');
  const body = new URLSearchParams((await sent).postData());
  expect(body.get('value').replace(/\r\n/g, '\n')).toBe('  first line\nsecond ');
  const notice = panel.locator('.ui-alert, .ui-okline').filter({ hasText: 'Saved api-token on local.' });
  await expect(notice).toContainText('It ends in a space.');
  await expect(notice).toBeFocused();
  await expect(panel.getByText('Typed value', { exact: true })).toBeVisible();
  expect(await page.content()).not.toContain('first line');
  await expect(open_).toHaveText('Change');
  await expect(open_).toHaveAccessibleName('Change api-token');
  await open_.press('Enter');
  await expect(panel.getByText('the current value is not shown').filter({ visible: true })).toBeVisible();
  await panel.screenshot({ path: info.outputPath('secrets-typed.png') });
  await open_.press('Enter');

  await panel.getByRole('button', { name: 'Remove typed value for api-token' }).focus();
  await page.keyboard.press('Enter');
  await expect(panel.getByText('Removed', { exact: true })).toBeVisible();
  await panel.getByRole('button', { name: 'api-token', exact: true }).press('Enter');
  await expect(panel.getByText('Brine’s file goes at the next Plan or Deploy.', { exact: true })).toBeVisible();
});

test('a save that fails shows an empty field and no success', async ({ page }) => {
  const panel = await open(page);
  await panel.locator('[data-set-secret="db-password"]').click();
  for (const [value, said] of [['refused', 'A file Brine did not write is at that path'], ['unknown', 'Not known whether db-password was written']]) {
    if (!(await panel.getByLabel('Value of db-password').isVisible())) await panel.locator('[data-set-secret="db-password"]').click();
    await panel.getByLabel('Value of db-password').fill(value);
    // Enter saves what was typed.
    await panel.getByLabel('Value of db-password').press('Enter');
    await expect(panel.getByText(said).first()).toBeVisible();
    await expect(panel.locator('textarea[name="value"]').last()).toHaveValue('');
    await expect(panel.getByText('Saved db-password')).toHaveCount(0);
  }
  // A lost answer empties the field and says the outcome is unknown.
  await page.route('**/managed-secrets/typed', (route) => route.abort());
  await panel.locator('[data-set-secret="db-password"]').click();
  await panel.getByLabel('Value of db-password').fill('lost');
  await panel.getByRole('button', { name: 'Save value' }).click();
  await expect(panel.getByText('Not known whether it was saved.')).toBeVisible();
  await expect(panel.getByLabel('Value of db-password')).toHaveValue('');
});

test('a page that is not secure says the value crosses the network unencrypted', async ({ page }) => {
  await page.addInitScript(() => Object.defineProperty(window, 'isSecureContext', { value: false }));
  const panel = await open(page);
  await panel.locator(setApiToken).click();
  await expect(panel.getByText('crosses the network unencrypted').first()).toBeVisible();
});

test('a new stack says on every visit that a secret is missing, until it is set', async ({ page }, info) => {
  await open(page);
  await page.goto(`${base}/stacks/new`);
  await page.getByRole('button', { name: /^PostgreSQL/ }).click();
  await page.getByRole('button', { name: /^Name, / }).click();
  await page.getByRole('group', { name: 'Apps' }).getByLabel('Name', { exact: true }).fill('recipe-pg-line');
  await page.locator('[data-create-submit]:visible').click();
  await page.waitForURL(/recipe-pg-line\?secret=/);
  const line = page.locator('#stack-secrets-needed');
  await expect(line).toContainText('1 secret missing');

  // Left and visited again, at an address that says nothing.
  await page.goto(`${base}/stacks`);
  await page.goto(`${base}${stackPath('recipe-pg-line')}`);
  await expect(line).toContainText('1 secret missing');
  await page.locator('#tab-Logs').click();
  await expect(line).toBeVisible();

  for (const theme of ['light', 'dark']) {
    for (const [size, width, height] of [['1280', 1280, 800], ['390', 390, 844]]) {
      await page.setViewportSize({ width, height });
      await page.evaluate((mode) => window.setBrineTheme(mode), theme);
      await page.goto(`${base}${stackPath('recipe-pg-line')}`);
      await expect(line).toContainText('1 secret missing');
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
      await page.screenshot({ path: info.outputPath(`needed-${theme}-${size}.png`) });
    }
  }

  await line.getByRole('button', { name: '1 secret missing' }).press('Enter');
  await expect(line).toContainText('pg-password');
  await line.getByRole('link', { name: 'Set' }).press('Enter');
  await page.waitForURL(/tab=variables/);
  await expect(line).toContainText('1 secret missing');
  await page.evaluate(() => { window.notReloaded = true; });
  const set = page.locator('[data-set-secret="pg-password"]');
  await set.scrollIntoViewIfNeeded();
  await set.press('Enter');
  await page.getByLabel('Value of pg-password').fill('synthetic-value');
  await page.getByLabel('Value of pg-password').press('Enter');
  await expect(line).toBeEmpty();
  await expect(line).toBeHidden();
  expect(await page.evaluate(() => window.notReloaded)).toBe(true);
});
