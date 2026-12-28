const { test, expect } = require('@playwright/test');

// Brine's own row on the Hosts page, on the fixture without sign-in.
const base = process.env.BRINE_FIXTURE_BASE_URL;
test.skip(!base, 'Read-only fixture required');

for (const theme of ['dark', 'light']) {
  for (const [label, width] of [['desktop', 1440], ['mobile', 390]]) {
    test(`Brine's own host is the first, with its engine, socket and state: ${theme} ${label}`, async ({ page }, testInfo) => {
      await page.addInitScript(t => localStorage.setItem('theme', t), theme);
      await page.setViewportSize({ width, height: 850 });
      await page.goto(base + '/hosts');
      await expect(page.locator('html')).toHaveAttribute('data-theme', theme);
      await expect(page.getByRole('heading', { name: 'All fine', level: 1 })).toBeVisible();
      await expect(page.getByRole('navigation', { name: 'Main navigation', exact: true }).getByRole('link', { name: 'Hosts', exact: true })).toHaveAttribute('aria-current', 'page');
      const row = page.locator('[data-host]').first();
      await expect(row.getByRole('img', { name: 'Connected' })).toBeVisible();
      // One host needs no tag to tell it from others.
      await expect(row.locator('.ui-here')).toHaveCount(0);
      await row.locator('.ui-opens-row').click();
      await expect(row).toContainText('Docker');
      await expect(row).toContainText('unused.sock');
      await expect(row.getByRole('link', { name: /^Open / })).toHaveAttribute('href', '/containers');
      await expect(page.locator('#hosts-add-off')).toBeHidden();
      await page.getByRole('button', { name: 'Cannot add a host' }).click();
      await expect(page.locator('#hosts-add-off')).toContainText('sign-in');
      await expect(page.getByRole('button', { name: 'Add a host', exact: true })).toHaveCount(0);
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
      await page.screenshot({ path: testInfo.outputPath(`hosts-${theme}-${label}.png`), fullPage: true });
    });
  }
}

test('the palette reaches Hosts and Enter on its own host opens its containers', async ({ page }) => {
  await page.goto(base + '/');
  await page.keyboard.press('ControlOrMeta+k');
  await page.locator('#palette-input').fill('hosts');
  await page.keyboard.press('Enter');
  await expect(page).toHaveURL(base + '/hosts');
  await page.waitForLoadState('load');
  await page.keyboard.press('j');
  await expect(page.locator('[data-host]').first()).toHaveAttribute('aria-selected', 'true');
  await page.keyboard.press('Enter');
  await expect(page).toHaveURL(base + '/containers');
});
