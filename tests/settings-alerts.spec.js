const { test, expect } = require('@playwright/test');
const root = process.env.BRINE_WEBHOOK_FIXTURE_BASE_URL;
test.skip(!root, 'Requires the disposable authenticated webhook fixture');

async function signIn(page) {
  await page.goto(`${root}/login?next=${encodeURIComponent('/settings/alerts')}`);
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL('**/settings/alerts');
}

test('Alert destinations are added, tested, edited and removed; keys are never shown', async ({ page }) => {
  await signIn(page);
  const add = page.getByRole('region', { name: 'Add a destination' });
  const saved = page.getByRole('region', { name: 'Destinations' });
  const token = 'synthetic-token-not-a-secret';

  // A private address, so a test never leaves this machine.
  await add.getByLabel('Topic address').fill('https://192.168.77.1/alerts');
  await add.getByLabel('Access token').fill(token);
  await add.getByLabel('Name').fill('Home ntfy');
  await expect(add.getByRole('checkbox', { name: 'A deploy succeeded' })).not.toBeChecked();
  await expect(add.getByRole('checkbox', { name: 'A backup failed' })).toBeChecked();
  await expect(add.getByRole('checkbox', { name: 'An app broke, and is fine again' })).toBeChecked();
  await expect(add.getByRole('checkbox', { name: 'A later version exists' })).not.toBeChecked();
  await add.getByRole('button', { name: 'Add', exact: true }).click();
  const home = saved.getByRole('article', { name: 'Home ntfy' });
  await expect(home).toContainText('https://192.168.77.1/alerts');
  await expect(home.getByRole('button', { name: 'Send a test to Home ntfy' })).toBeFocused();

  // Keyboard alone: the fields follow the kind.
  await add.getByLabel('Kind').focus();
  await page.keyboard.press('s');
  await expect(add.getByLabel('Webhook URL')).toBeVisible();
  await add.getByLabel('Webhook URL').fill('https://192.168.77.2/services/synthetic-hook');
  await add.getByRole('button', { name: 'Add', exact: true }).focus();
  await page.keyboard.press('Enter');
  await expect(saved.getByRole('article', { name: 'Slack' })).toBeVisible();
  expect(await page.content()).not.toContain('synthetic-hook');
  expect(await page.content()).not.toContain(token);

  await home.getByRole('button', { name: 'Send a test to Home ntfy' }).click();
  await expect(home).toContainText('If it is on a private network, say so under Edit.');

  // Plain http needs the tick, on this destination alone.
  await home.getByText('Edit', { exact: true }).click();
  await home.getByLabel('Topic address').fill('http://192.168.77.1/alerts');
  await home.getByRole('button', { name: 'Save' }).click();
  await expect(home).toContainText('turn on “On this machine or a private network”');
  await home.getByRole('checkbox', { name: 'On this machine or a private network' }).focus();
  await page.keyboard.press('Space');
  await Promise.all([page.waitForEvent('load'), home.getByRole('button', { name: 'Save' }).click()]);
  await expect(home).toContainText('http://192.168.77.1/alerts · private network');

  await home.getByText('Edit', { exact: true }).click();
  await home.getByRole('checkbox', { name: 'A deploy succeeded' }).check();
  await Promise.all([page.waitForEvent('load'), home.getByRole('button', { name: 'Save' }).click()]);
  await home.getByText('Edit', { exact: true }).click();
  await expect(home.getByRole('checkbox', { name: 'A deploy succeeded' })).toBeChecked();

  for (const theme of ['light', 'dark']) {
    for (const width of [1440, 390]) {
      await page.setViewportSize({ width, height: 1000 });
      await page.evaluate(value => { localStorage.setItem('theme', value); document.documentElement.dataset.theme = value; }, theme);
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
      await page.screenshot({ path: test.info().outputPath(`alerts-${theme}-${width}.png`), fullPage: true });
    }
  }

  for (const name of ['Home ntfy', 'Slack']) {
    await page.getByRole('button', { name: `Remove ${name}` }).click();
    await page.locator('#confirm-modal').getByRole('button', { name: 'Remove destination' }).click();
    await expect(saved.getByRole('article', { name })).toHaveCount(0);
  }
  await expect(saved).toHaveCount(0);
});

test('An e-mail destination keeps its connection folded and its password unshown', async ({ page }) => {
  await signIn(page);
  const add = page.locator('form[hx-post="/settings/alerts"]');
  const saved = page.getByRole('region', { name: 'Destinations' });
  const password = 'synthetic mail password';

  await page.locator('#alert-new-kind').focus();
  await page.keyboard.press('e');
  // The other kinds have an address too, so wait for what only e-mail has.
  const connection = add.locator('[aria-controls="alert-new-connection"]');
  await expect(connection).toBeVisible();
  await expect(add.locator('#alert-new-connection')).toBeHidden();
  // Nothing listens there, so a test never leaves this machine.
  await add.locator('#alert-new-address').fill('127.0.0.1');
  await add.locator('#alert-new-user').fill('brine');
  await add.locator('#alert-new-key').fill(password);
  await add.locator('#alert-new-from').fill('brine@example.com');
  await add.locator('#alert-new-to').fill('me@example.com, you@example.org');
  await add.locator('#alert-new-name').fill('Mail');
  await add.locator('button[type="submit"]').click();
  await expect(page.locator('#alert-new-result')).toContainText('say so under Connection');

  await connection.focus();
  await page.keyboard.press('Enter');
  await add.locator('#alert-new-port').fill('1');
  await add.locator('#alert-new-private').focus();
  await page.keyboard.press('Space');
  await Promise.all([page.waitForEvent('load'), add.locator('button[type="submit"]').click()]);
  const mail = saved.getByRole('article', { name: 'Mail' });
  await expect(mail).toContainText('127.0.0.1 · private network · to me@example.com, you@example.org');
  expect(await page.content()).not.toContain(password);
  await mail.getByRole('button', { name: 'Send a test to Mail' }).click();
  await expect(mail).toContainText('Cannot connect to the mail server.');

  await mail.getByRole('button', { name: 'Edit Mail' }).click();
  await expect(mail.locator('input[name="port"]')).toBeVisible();
  await expect(mail.locator('input[name="key"]')).toHaveValue('');
  await mail.locator('input[name="port"]').fill('2');
  await mail.locator('button[type="submit"]', { hasText: 'Save' }).click();
  await expect(mail).toContainText('Enter the password.');

  for (const theme of ['light', 'dark']) {
    for (const width of [1440, 390]) {
      await page.setViewportSize({ width, height: 1000 });
      await page.evaluate(value => { localStorage.setItem('theme', value); document.documentElement.dataset.theme = value; }, theme);
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
      await page.screenshot({ path: test.info().outputPath(`mail-${theme}-${width}.png`), fullPage: true });
    }
  }

  await mail.getByRole('button', { name: 'Remove Mail' }).click();
  await page.locator('#confirm-modal').getByRole('button', { name: 'Remove destination' }).click();
  await expect(mail).toHaveCount(0);
});
