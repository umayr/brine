const { test, expect } = require('@playwright/test');
const base = process.env.BRINE_FIXTURE_BASE_URL;

test('images: head with count and Pull, a filter, and Image / Used by / Size / Created columns', async ({ page }) => {
  await page.goto(`${base}/images`);
  await expect(page.locator('[data-inventory-count]')).toHaveText('3');
  const table = page.getByRole('table', { name: 'Images' });
  for (const name of ['Image', 'Used by', 'Size', 'Created']) await expect(table.getByRole('columnheader', { name })).toBeVisible();
  const grafana = table.getByRole('row').filter({ hasText: 'grafana/grafana:11.4' });
  await expect(grafana).toContainText('observability');
  await expect(grafana).toContainText('405.3 MB');
  await expect(grafana.locator('time[data-relative]')).toHaveText(/ago/);
  await expect(grafana.locator('time[data-relative]')).toHaveAttribute('title', /\d{4}/);
  await expect(page.getByRole('button', { name: 'Pull image' })).toBeVisible();
  const filter = page.getByRole('searchbox', { name: 'Search images' });
  await page.keyboard.press('/');
  await expect(filter).toBeFocused();
  await filter.fill('prom');
  await expect(page.locator('#images-body tr[data-inventory-row]:visible')).toHaveCount(1);
  await filter.fill('nothing-like-this');
  await expect(page.locator('[data-inventory-summary]')).toContainText('No matching results');
});

for (const colorScheme of ['light', 'dark']) {
  test(`images on a phone are cards with Remove visible: ${colorScheme}`, async ({ page }, testInfo) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await page.emulateMedia({ colorScheme });
    await page.goto(`${base}/images`);
    const card = page.locator('#images-body tr[data-inventory-row]').first();
    await expect(card).toBeVisible();
    await expect(page.locator('thead')).toBeHidden();
    await expect(card.getByRole('button', { name: 'Remove' })).toBeInViewport({ ratio: 1 });
    await expect(page.getByRole('button', { name: 'Pull image' })).toBeInViewport({ ratio: 1 });
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
    // A long image reference wraps inside its card.
    expect(await card.locator('td.ui-cell-name').evaluate(cell => {
      cell.textContent = 'localhost/dill-snapshot/' + 'a'.repeat(64);
      const main = document.querySelector('main');
      return main.scrollWidth <= main.clientWidth;
    })).toBe(true);
    await page.screenshot({ path: testInfo.outputPath('images-mobile.png'), fullPage: true });
  });
}
