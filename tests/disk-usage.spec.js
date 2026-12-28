const { test, expect } = require('@playwright/test');

const base = process.env.BRINE_LOCAL_DEPLOY_BASE_URL;

test('disk usage lists what can be removed and removes only what is chosen', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(`${base}/resources/images`);
  await page.locator('a[href$="/resources/disk"]').click();

  await expect(page.locator('[data-disk="build-cache"]')).toContainText('not reported');
  await expect(page.locator('[data-disk="unused"]')).toContainText('up to');
  await expect(page.getByText('needed to restore data')).toBeVisible();

  const boxes = page.getByRole('checkbox');
  await expect(boxes.first()).toBeVisible();
  // Images no stack here ran are not chosen unasked.
  for (const box of await page.locator('[data-disk-others] input[type="checkbox"]').all()) {
    await expect(box).not.toBeChecked();
  }
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);

  for (const box of await boxes.all()) if (await box.isChecked()) await box.press('Space');
  await boxes.first().press('Space');
  await page.locator('[data-disk-remove]').press('Enter');
  await page.locator('#confirm-modal').getByRole('button', { name: 'Remove images' }).press('Enter');
  await expect(page.locator('#disk-result')).toBeVisible();
  await expect(page.locator('[data-disk-results] li').filter({ hasText: 'removed' })).toHaveCount(1);
});
