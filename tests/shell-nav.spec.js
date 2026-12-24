const { test, expect } = require('@playwright/test');

const baseURL = process.env.BRINE_FIXTURE_BASE_URL;
test.skip(!baseURL, 'Set BRINE_FIXTURE_BASE_URL to a read-only fixture');

test('every section is reachable on a phone without scrolling the navigation sideways', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(new URL('/settings', baseURL).href);
  const nav = page.getByRole('navigation', { name: 'Main navigation', exact: true });
  expect(await nav.evaluate(n => n.scrollWidth - n.clientWidth)).toBeLessThanOrEqual(0);
  for (const link of await nav.getByRole('link').all()) await expect(link).toBeInViewport({ ratio: 1 });
  const more = nav.getByRole('button', { name: 'More' });
  await expect(more).toHaveAttribute('aria-current', 'true');
  await more.click();
  const sheet = page.getByRole('dialog', { name: 'More pages' });
  for (const link of await sheet.getByRole('link').all()) await expect(link).toBeInViewport({ ratio: 1 });
  await expect(sheet.locator('[aria-current="page"]')).toBeInViewport({ ratio: 1 });
  // Every section of the wide header is on the bar or in the sheet.
  const there = [...await nav.locator('a').evaluateAll(all => all.map(a => a.getAttribute('href'))), ...await sheet.locator('a').evaluateAll(all => all.map(a => a.getAttribute('href')))];
  const wide = await page.locator('.ui-shell-nav a, .ui-shell-more a').evaluateAll(all => all.map(a => a.getAttribute('href')));
  expect(wide.filter(href => !there.includes(href))).toEqual([]);
});

test('a key hint on a filled button is as readable as its label', async ({ page }) => {
  await page.addInitScript(() => localStorage.setItem('theme', 'light'));
  await page.goto(new URL('/stacks', process.env.BRINE_LOCAL_DEPLOY_BASE_URL).href);
  await page.locator('a[href^="/stacks/"]:not([href="/stacks/new"])').first().click();
  const plan = page.locator('#host-plan-button');
  const label = await plan.evaluate(button => getComputedStyle(button).color);
  await expect(plan.locator('.ui-kbd')).toHaveCSS('color', label);
});
