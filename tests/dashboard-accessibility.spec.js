const { test, expect } = require('@playwright/test');
const base = process.env.BRINE_FIXTURE_BASE_URL;

for (const colorScheme of ['light', 'dark']) {
  for (const width of [320, 390, 768, 1440]) {
    test(`dashboard hierarchy and keyboard actions at ${width}px in ${colorScheme}`, async ({ page }, testInfo) => {
      await page.setViewportSize({ width, height: 850 });
      await page.emulateMedia({ colorScheme });
      await page.goto(base + '/');
      await expect(page.locator('html')).toHaveAttribute('data-theme', colorScheme);
      await expect(page.getByRole('heading', { name: 'Dashboard' })).toBeVisible();
      // Needs attention is the first thing in the page content.
      const attention = page.getByRole('region', { name: /need.* attention/ });
      await expect(attention).toBeVisible();
      const main = page.locator('main');
      expect((await attention.boundingBox()).y).toBeLessThan((await page.getByRole('navigation', { name: 'Inventory summary' }).boundingBox()).y);
      const link = attention.getByRole('link', { name: 'Open: media Not running' });
      await expect(link).toBeVisible();
      await expect(attention).toContainText('jellyfin: Exited (0) 2 hours ago');
      await link.focus();
      await expect(link).toBeFocused();
      await expect(link).toHaveCSS('outline-style', 'solid');
      const summary = page.getByRole('navigation', { name: 'Inventory summary' });
      await expect(summary.getByRole('link', { name: /containers running/ })).toHaveAttribute('href', '/containers');
      await expect(summary.getByRole('link', { name: /stacks/ })).toHaveAttribute('href', '/stacks');
      await expect(summary.getByRole('link', { name: /images/ })).toHaveAttribute('href', '/images');
      await expect(main).toContainText('Container and image counts are from the local engine.');
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
      await page.screenshot({ path: testInfo.outputPath('dashboard.png'), fullPage: true });
      await page.keyboard.press('Enter');
      await expect(page).toHaveURL(new URL('/stacks/media', base).href);
    });
  }
}
