const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');
const base = process.env.BRINE_FIXTURE_BASE_URL;
const big = process.env.BRINE_BIG_FIXTURE_BASE_URL;

for (const colorScheme of ['light', 'dark']) {
  for (const width of [320, 390, 768, 1440]) {
    test(`dashboard hierarchy and keyboard actions at ${width}px in ${colorScheme}`, async ({ page }, testInfo) => {
      await page.setViewportSize({ width, height: 850 });
      await page.emulateMedia({ colorScheme });
      await page.goto(base + '/');
      await expect(page.locator('html')).toHaveAttribute('data-theme', colorScheme);
      // A stack that someone stopped is in the list and is no alert.
      const headline = page.getByRole('heading', { level: 1 });
      await expect(headline).toHaveText('1 stopped');
      await expect(page.getByRole('list', { name: 'What needs you' })).toHaveCount(0);
      await expect(page.locator('[data-stack="media"]')).toHaveAttribute('data-level', 'off');
      // The counts behind the headline open with the keyboard.
      const counts = page.getByText('3 of 4 containers run.');
      await expect(counts).toBeHidden();
      await page.locator('.ui-head-title .ui-opens').focus();
      await page.keyboard.press('Enter');
      await expect(counts).toBeVisible();
      await page.keyboard.press('Enter');
      // One that ended with an error is: the headline says it first, then what needs you, then the stacks.
      await page.goto(big + '/');
      await expect(headline).toContainText(/needs? you/);
      const attention = page.getByRole('list', { name: 'What needs you' });
      await expect(attention).toBeVisible();
      expect((await headline.boundingBox()).y).toBeLessThan((await attention.boundingBox()).y);
      expect((await attention.boundingBox()).y).toBeLessThan((await page.locator('[data-stack-list]').boundingBox()).y);
      const link = attention.getByRole('link', { name: 'Open: sandbox db crashed' });
      await expect(link).toBeVisible();
      await expect(attention).toContainText('Exited (1) 40 minutes ago');
      await link.focus();
      await expect(link).toBeFocused();
      await expect(link).toHaveCSS('outline-style', 'solid');
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
      await page.screenshot({ path: testInfo.outputPath('dashboard.png'), fullPage: true });
      await page.keyboard.press('Enter');
      await expect(page).toHaveURL(new URL(stackPath('sandbox'), big).href);
    });
  }
}
