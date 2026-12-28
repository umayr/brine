const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

// The one fixture that lets a stack be created from a recipe.
const base = process.env.BRINE_RECIPES_BASE_URL;

for (const [label, width] of [['desktop', 1280], ['narrow', 390]]) {
  test(`a stack is created from a recipe and nothing else is replaced (${label})`, async ({ page }) => {
    await page.setViewportSize({ width, height: 850 });
    const fits = () => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth);
    const name = `recipe-pg-${label}`;
    const entry = page.getByRole('group', { name: 'Apps' }).getByLabel('Name', { exact: true });
    const create = async () => {
      await page.goto(new URL('/stacks/new', base).href);
      await page.getByRole('button', { name: /^PostgreSQL/ }).click();
      await page.getByRole('button', { name: /^Name, / }).click();
      await expect(page.getByLabel('Local port')).toHaveValue('5432');
      await entry.fill(name);
      expect(await fits()).toBe(true);
      await page.locator('[data-create-submit]:visible').click();
    };

    await create();
    // Its secret is still to be set, so nothing is planned.
    await expect(page).toHaveURL(new URL(`${stackPath(name)}?secret=pg-password`, base).href);
    const missing = page.getByRole('status').filter({ hasText: '1 secret missing' });
    await missing.getByRole('button', { name: '1 secret missing' }).press('Enter');
    await expect(missing).toContainText('pg-password');
    expect(await fits()).toBe(true);
    await page.getByRole('tab', { name: 'Compose' }).click();
    await expect(page.getByRole('button', { name: 'inputs.pkl' })).toBeVisible();
    expect(await fits()).toBe(true);

    await create();
    await expect(entry).toHaveAccessibleDescription(/already exists/);
  });
}

test('Building blocks lists the snippets, and no ready-made stack', async ({ page }) => {
  await page.goto(new URL('/recipes', base).href);
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Building blocks');
  const blocks = page.getByRole('table', { name: 'Building blocks', exact: true });
  await expect(blocks).toBeVisible();
  await expect(blocks.locator('time[data-relative]').first()).toHaveAttribute('title', /UTC|\d/);
  await expect(page.getByRole('link', { name: /^Use / })).toHaveCount(0);
});
