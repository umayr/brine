const { test, expect } = require('@playwright/test');

const baseURL = process.env.BRINE_FIXTURE_BASE_URL;
test.skip(!baseURL, 'Set BRINE_FIXTURE_BASE_URL to run populated fixture checks');

for (const theme of ['dark', 'light']) {
  for (const [label, size] of [['desktop', { width: 1440, height: 900 }], ['mobile', { width: 390, height: 850 }]]) {
    test(`plan marks a manual hook and leaves an ordinary hook alone: ${theme} ${label}`, async ({ page }, testInfo) => {
      await page.emulateMedia({ colorScheme: theme });
      await page.setViewportSize(size);
      await page.goto(new URL('/stacks/homepage', baseURL).href);
      await page.locator('#plan-button').click();
      const result = page.locator('#plan-result');
      const manual = result.locator('[data-hook-manual]');
      await expect(manual).toHaveCount(1);
      await expect(manual).toContainText('manual hook');
      await expect(manual).toContainText('beforeUp seed: fixture-web');
      await expect(manual).toContainText('does not run it and needs an earlier successful dill job run');
      const ordinary = result.locator('.ui-diff-res:not([data-hook-manual])').filter({ hasText: 'beforeUp migrate' });
      await expect(ordinary).toContainText('hook');
      await expect(ordinary).not.toContainText('manual');
      await expect(ordinary).not.toContainText('does not run');
      const box = await manual.boundingBox();
      expect(box.x + box.width).toBeLessThanOrEqual(size.width);
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(size.width);
      await page.screenshot({ path: testInfo.outputPath(`manual-hook-${theme}-${label}.png`) });
    });
  }
}
