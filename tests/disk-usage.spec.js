const { test, expect } = require('@playwright/test');

const base = process.env.BRINE_LOCAL_DEPLOY_BASE_URL;

test('disk usage lists what can be removed and removes only what is chosen', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(`${base}/resources/images`);
  await page.getByRole('link', { name: 'Disk usage' }).click();

  const table = page.getByRole('table', { name: /Disk usage on/ });
  await expect(table.getByRole('row', { name: /Build cache/ })).toContainText('not reported');
  await expect(table.getByRole('row', { name: /Unused images/ })).toContainText('up to');
  await expect(page.getByText('needed to restore data')).toBeVisible();

  const boxes = page.getByRole('checkbox');
  await expect(boxes.first()).toBeVisible();
  // Images no stack here ran are not chosen unasked.
  for (const box of await page.getByRole('group', { name: 'Not run by a stack here' }).getByRole('checkbox').all()) {
    await expect(box).not.toBeChecked();
  }
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);

  for (const box of await boxes.all()) if (await box.isChecked()) await box.press('Space');
  await boxes.first().press('Space');
  await page.getByRole('button', { name: 'Remove chosen images' }).press('Enter');
  await page.locator('#confirm-modal').getByRole('button', { name: 'Remove images' }).press('Enter');
  await expect(page.getByRole('heading', { name: 'Removed', exact: true })).toBeVisible();
  await expect(page.locator('.disk-list li').filter({ hasText: 'removed' })).toHaveCount(1);
});
