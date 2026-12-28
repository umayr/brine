const { test, expect } = require('@playwright/test');
const root = process.env.BRINE_WEBHOOK_FIXTURE_BASE_URL;
test.skip(!root, 'Requires the disposable authenticated webhook fixture');

test('People explains the roles and names Brine where others are let in', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(`${root}/login?next=${encodeURIComponent('/settings/people')}`);
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();

  const roles = page.locator('#roles');
  await expect(roles).toBeHidden();
  await page.locator('[aria-controls="roles"]').press('Enter');
  await expect(roles.getByRole('listitem')).toHaveCount(3);

  // The fixture is on this machine, so its own origin can be Brine's address.
  await page.locator('[aria-controls="let-in"]').click();
  await expect(page.locator('#let-in code').first()).toHaveText(`${root}/login/oidc/callback`);
  await expect(page.locator('#let-in')).toContainText(`--public-url ${root} `);
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
});
