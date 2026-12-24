const { test, expect } = require('@playwright/test');
const baseURL = process.env.BRINE_FIXTURE_BASE_URL;

test('the native stack inventory table is named', async ({ page }) => {
  await page.goto(new URL('/stacks', baseURL).href);
  const table = page.getByRole('table', { name: 'Stacks' });
  await expect(table.getByRole('link', { name: 'homepage', exact: true })).toBeVisible();
});

for (const width of [320, 390]) {
  test(`phone stack inventory renders rows with no sideways scroll at ${width}px`, async ({ page }, testInfo) => {
    await page.setViewportSize({ width, height: 850 });
    await page.goto(new URL('/stacks', baseURL).href);
    const table = page.getByRole('table', { name: 'Stacks' });
    const rows = table.locator('tbody tr.ui-row');
    await expect(rows.first()).toBeVisible();
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
    for (const row of await rows.all()) {
      for (const selector of ['td.ui-tv-name', '.ui-tv-state .ui-mark', 'td.ui-tv-version', 'td.ui-tv-deployed']) {
        const cell = row.locator(selector);
        await expect(cell).toBeVisible();
        const box = await cell.boundingBox();
        expect(box.x).toBeGreaterThanOrEqual(0);
        expect(box.x + box.width).toBeLessThanOrEqual(width + 1);
      }
      const box = await row.locator('.ui-tv-name a').boundingBox();
      expect(box.height, 'stack name touch target').toBeGreaterThanOrEqual(24);
    }
    // The table keeps its header cells for assistive technology.
    await expect(table.getByRole('columnheader', { name: 'Deployed' })).toBeAttached();
    await page.screenshot({ path: testInfo.outputPath('stack-rows.png'), fullPage: true });
  });
}

test('desktop keeps the native table with column labels', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 850 });
  await page.goto(new URL('/stacks', baseURL).href);
  const table = page.getByRole('table', { name: 'Stacks' });
  for (const name of ['Name', 'State', 'Address', 'Version', 'Deployed']) await expect(table.getByRole('columnheader', { name })).toBeVisible();
  expect(await table.locator('tbody tr.ui-row').first().evaluate(el => getComputedStyle(el).display)).toBe('table-row');
});

test('stack deployed time is relative with the exact time on focus', async ({ browser }) => {
  const activity = process.env.BRINE_ACTIVITY_FIXTURE_BASE_URL;
  test.skip(!activity, 'Activity fixture required');
  const context = await browser.newContext();
  const page = await context.newPage();
  await page.goto(new URL('/login', activity).href);
  await page.getByLabel('Username').fill('admin');
  await page.getByLabel('Password').fill(process.env.BRINE_VISUAL_PASSWORD);
  await page.getByRole('button', { name: /sign in|log in/i }).click();
  await expect(page).toHaveURL(new URL('/', activity).href);
  await page.goto(new URL('/stacks', activity).href);
  const cell = page.locator('.ui-tv-deployed', { has: page.locator('time') }).first();
  const stamp = cell.locator('time');
  await expect(stamp).toHaveText(/ago|in |just now/);
  await expect(stamp).toHaveAttribute('title', /UTC/);
  await stamp.focus();
  await expect(cell.locator('.exact-time')).toBeVisible();
  await expect(page).toHaveURL(/\/stacks$/);
  await context.close();
});
