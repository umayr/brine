const { test, expect } = require('@playwright/test');

const baseURL = process.env.BRINE_FIXTURE_BASE_URL;
test.skip(!baseURL, 'Set BRINE_FIXTURE_BASE_URL to a read-only fixture');

test('every section is reachable on a phone without scrolling the navigation sideways', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(new URL('/settings', baseURL).href);
  const nav = page.locator('.ui-shell-nav');
  expect(await nav.evaluate(n => n.scrollWidth - n.clientWidth)).toBeLessThanOrEqual(0);
  for (const link of await nav.getByRole('link').all()) await expect(link).toBeInViewport({ ratio: 1 });
  await expect(nav.locator('[aria-current="page"]')).toBeInViewport({ ratio: 1 });
});
