const { test, expect } = require('@playwright/test');
const root = process.env.BRINE_WEBHOOK_FIXTURE_BASE_URL;
test.skip(!root, 'Requires the disposable authenticated webhook fixture');

test('A registry login is saved, tested, never shown again and removed, by keyboard', async ({ page }) => {
  const secret = 'synthetic-password-not-a-secret';
  await page.goto(`${root}/login?next=${encodeURIComponent('/settings/registries')}`);
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL('**/settings/registries');
  const saved = page.getByRole('region', { name: 'Saved' });
  await expect(saved).toContainText('No logins saved.');
  // The fixture's engine is one with registry mirrors.
  await expect(saved).toContainText('A Docker Hub login is not used to pull on');

  const type = async (address, user) => {
    await page.getByLabel('Address', { exact: true }).focus();
    await page.keyboard.type(address);
    await page.keyboard.press('Tab');
    await page.keyboard.type(user);
    await page.keyboard.press('Tab'); // the help of the next field
    await page.keyboard.press('Tab');
    await page.keyboard.type(secret);
  };
  const add = page.getByRole('region', { name: 'Add a login' });
  await type('https://ghcr.io/acme', 'bot');
  await page.keyboard.press('Enter');
  await expect(add).toContainText('Enter the registry\'s address alone');
  await page.getByLabel('Address', { exact: true }).fill('');
  await page.getByLabel('User name', { exact: true }).fill('');
  await page.getByLabel('Password or token', { exact: true }).fill('');

  // An address that each host has for itself is not offered to all of them.
  const all = add.getByRole('checkbox', { name: 'All, also those added later' });
  const own = add.getByText('This address is another registry on each host');
  await type('localhost:5000', 'bot');
  await expect(all).toBeHidden();
  await expect(own).toBeVisible();
  await expect(add.getByRole('checkbox')).toHaveCount(1);
  await expect(add.getByRole('checkbox')).not.toBeChecked();
  for (const [colorScheme, width] of [['dark', 1440], ['light', 390]]) {
    await page.emulateMedia({ colorScheme });
    await page.setViewportSize({ width, height: 1000 });
    await page.screenshot({ path: test.info().outputPath(`settings-registries-own-${colorScheme}-${width}.png`), fullPage: true });
  }
  await page.keyboard.press('Enter');
  await expect(add).toContainText('Choose the hosts that may use it');
  await page.getByLabel('Address', { exact: true }).fill('');
  await page.getByLabel('Address', { exact: true }).blur();
  await expect(all).toBeChecked();
  await expect(own).toBeHidden();
  await page.getByLabel('User name', { exact: true }).fill('');
  await page.getByLabel('Password or token', { exact: true }).fill('');

  // Single hosts are offered once "All" is off, and one must be chosen.
  await type('GHCR.io', 'bot');
  await expect(add.getByRole('checkbox')).toHaveCount(1);
  await page.keyboard.press('Tab');
  await page.keyboard.press('Space');
  await expect(add.getByRole('checkbox')).toHaveCount(2);
  await page.keyboard.press('Tab');
  await page.keyboard.press('Space');
  await page.keyboard.press('Enter');
  await expect(saved.getByRole('heading', { name: 'ghcr.io' })).toBeVisible();
  expect(await page.content()).not.toContain(secret);

  await saved.getByRole('button', { name: 'Test ghcr.io' }).focus();
  await page.keyboard.press('Enter');
  await expect(saved).toContainText('Works: ghcr.io accepted the login');
  await type('registry.example.com:5000', 'refused');
  await page.keyboard.press('Enter');
  await saved.getByRole('button', { name: 'Test registry.example.com:5000' }).click();
  await expect(saved).toContainText('Refused: registry.example.com:5000 did not accept the login');

  for (const colorScheme of ['dark', 'light']) {
    await page.emulateMedia({ colorScheme });
    for (const width of [1440, 390]) {
      await page.setViewportSize({ width, height: 1000 });
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
      await page.screenshot({ path: test.info().outputPath(`settings-registries-${colorScheme}-${width}.png`), fullPage: true });
    }
  }

  page.on('dialog', () => { throw new Error('the browser\'s own dialog'); });
  for (const name of ['ghcr.io', 'registry.example.com:5000']) {
    const remove = page.getByRole('button', { name: `Remove ${name}` });
    await remove.focus();
    await page.keyboard.press('Enter');
    await page.locator('#confirm-modal').getByRole('button', { name: 'Remove login' }).press('Enter');
    await expect(remove).toHaveCount(0);
  }
  await expect(saved).toContainText('No logins saved.');
});
