const { test, expect } = require('@playwright/test');
const base = process.env.BRINE_FIXTURE_BASE_URL;

test('images: a line each with what uses it and its size, the rest behind it, a filter and Pull', async ({ page }) => {
  await page.goto(`${base}/resources/images`);
  const row = name => page.locator(`#images-body [data-inventory-row][data-name="${name}"]`);
  await expect(page.locator('#images-body [data-inventory-row]')).toHaveCount(4);
  const grafana = row('grafana/grafana:11.4');
  await expect(grafana).toContainText('observability');
  await expect(grafana).toContainText('405.3 MB');
  await expect(row('example/unused:1')).toContainText('unused');
  // Only what nothing uses can be removed.
  await expect(grafana.getByRole('button', { name: /^Remove/ })).toHaveCount(0);
  await expect(row('example/unused:1').getByRole('button', { name: 'Remove example/unused:1' })).toBeVisible();
  await expect(grafana.locator('time[data-relative]')).toBeHidden();
  await grafana.locator('.ui-opens-row').click();
  await expect(grafana.locator('time[data-relative]')).toHaveText(/ago/);
  await expect(grafana.locator('time[data-relative]')).toHaveAttribute('title', /\d{4}/);
  await expect(page.getByRole('button', { name: 'Pull image' })).toBeVisible();
  const filter = page.getByRole('searchbox', { name: 'Search images' });
  await page.keyboard.press('/');
  await expect(filter).toBeFocused();
  await filter.fill('prom');
  await expect(page.locator('#images-body [data-inventory-row]:visible')).toHaveCount(1);
  await filter.fill('nothing-like-this');
  await expect(page.locator('[data-inventory-summary]')).toHaveText('No matches');
});

for (const colorScheme of ['light', 'dark']) {
  test(`images on a phone are lines that open with Remove: ${colorScheme}`, async ({ page }, testInfo) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await page.emulateMedia({ colorScheme });
    await page.goto(`${base}/resources/images`);
    const card = page.locator('#images-body [data-name="example/unused:1"]');
    await expect(card).toBeVisible();
    const remove = card.getByRole('button', { name: /^Remove/ });
    await expect(remove).toBeHidden();
    await card.locator('.ui-opens-row').click();
    await expect(remove).toBeInViewport({ ratio: 1 });
    expect((await remove.boundingBox()).height).toBeGreaterThanOrEqual(44);
    await expect(page.getByRole('button', { name: 'Pull image' })).toBeInViewport({ ratio: 1 });
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
    // A long image reference wraps inside its line.
    expect(await card.locator('.ui-lines-says b').evaluate(cell => {
      cell.textContent = 'localhost/dill-snapshot/' + 'a'.repeat(64);
      const main = document.querySelector('main');
      return main.scrollWidth <= main.clientWidth;
    })).toBe(true);
    await page.screenshot({ path: testInfo.outputPath('images-mobile.png'), fullPage: true });
  });
}
