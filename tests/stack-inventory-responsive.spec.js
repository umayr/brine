const { test, expect } = require('@playwright/test');
const baseURL = process.env.BRINE_FIXTURE_BASE_URL;

test('the native stack inventory table is named independently of its region', async ({ page }) => {
  await page.goto(new URL('/stacks', baseURL).href);
  const region = page.getByRole('region', { name: 'Stacks table' });
  const table = region.getByRole('table');
  await expect(table.getByRole('link', { name: 'homepage', exact: true })).toBeVisible();
  await expect(table).toHaveAccessibleName('Stacks');
});

for (const width of [320, 390]) {
  test(`phone stack inventory renders rows as cards with every field and action visible at ${width}px`, async ({ page }, testInfo) => {
    await page.setViewportSize({ width, height: 850 });
    await page.goto(new URL('/stacks', baseURL).href);
    const region = page.getByRole('region', { name: 'Stacks table' });
    const rows = region.locator('tbody tr[id]');
    await expect(rows.first()).toBeVisible();
    expect(await region.evaluate(el => el.scrollWidth <= el.clientWidth + 1), 'no horizontal scrolling').toBe(true);
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
    for (const row of await rows.all()) {
      for (const label of ['Name', 'Source', 'Runtime', 'Containers', 'Updated', 'Actions']) {
        const cell = row.locator(`td[data-label="${label}"]`);
        await expect(cell).toBeVisible();
        const box = await cell.boundingBox();
        expect(box.x).toBeGreaterThanOrEqual(0);
        expect(box.x + box.width).toBeLessThanOrEqual(width + 1);
      }
      for (const name of ['Deploy', 'Edit', 'Delete']) {
        const action = row.getByRole(name === 'Edit' ? 'link' : 'button', { name, exact: true });
        await action.scrollIntoViewIfNeeded();
        await expect(action).toBeInViewport();
        const box = await action.boundingBox();
        expect(box.x + box.width).toBeLessThanOrEqual(width + 1);
        expect(box.height).toBeGreaterThanOrEqual(24);
      }
      const link = row.locator('a.stack-link');
      const box = await link.boundingBox();
      expect(box.height, 'stack name touch target').toBeGreaterThanOrEqual(24);
    }
    // Labels are presentational; the table keeps its header cells for assistive technology.
    await expect(region.getByRole('columnheader', { name: 'Updated' })).toBeAttached();
    await expect(rows.first().getByRole('button', { name: 'Delete' })).toHaveAccessibleDescription('homepage');
    await page.screenshot({ path: testInfo.outputPath('stack-cards.png'), fullPage: true });

    await region.focus();
    await region.evaluate(el => el.dataset.beforeRefresh = 'yes');
    await page.evaluate(() => htmx.trigger('#stack-inventory', 'refresh-stacks'));
    await expect(region).not.toHaveAttribute('data-before-refresh', 'yes');
    await expect(region).toBeFocused();
    await expect(region.locator('tbody tr[id]').first().locator('td[data-label="Updated"] time')).toHaveText(/ago|in |just now/);
  });
}

test('desktop keeps the native table with column labels and actions visible', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 850 });
  await page.goto(new URL('/stacks', baseURL).href);
  const region = page.getByRole('region', { name: 'Stacks table' });
  await expect(region.getByRole('columnheader', { name: 'Updated' })).toBeVisible();
  await expect(region.getByRole('button', { name: 'Delete' }).first()).toBeVisible();
  expect(await region.locator('tbody tr[id]').first().evaluate(el => getComputedStyle(el).display)).toBe('table-row');
});

test('stack updated time is relative with the exact time on focus', async ({ page }) => {
  await page.goto(new URL('/stacks', baseURL).href);
  const stamp = page.locator('#stack-row-homepage td[data-label="Updated"] time');
  await expect(stamp).toHaveText(/ago|in |just now/);
  await expect(stamp).toHaveAttribute('title', /UTC/);
  await stamp.focus();
  await expect(page.locator('#stack-row-homepage .exact-time')).toBeVisible();
  await expect(page).toHaveURL(/\/stacks$/);
});
