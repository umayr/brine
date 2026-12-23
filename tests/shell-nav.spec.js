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

test('a key hint on a filled button is as readable as its label', async ({ page }) => {
  await page.addInitScript(() => localStorage.setItem('theme', 'light'));
  await page.goto(new URL('/stacks', process.env.BRINE_LOCAL_DEPLOY_BASE_URL).href);
  await page.locator('a[href^="/stacks/"]:not([href="/stacks/new"])').first().click();
  const plan = page.locator('#host-plan-button');
  const label = await plan.evaluate(button => getComputedStyle(button).color);
  await expect(plan.locator('.ui-kbd')).toHaveCSS('color', label);
});
