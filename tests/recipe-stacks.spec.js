const { test, expect } = require('@playwright/test');

// The one fixture that lets a stack be created from a recipe.
const base = process.env.BRINE_RECIPES_BASE_URL;

for (const [label, width] of [['desktop', 1280], ['narrow', 390]]) {
  test(`a stack is created from a recipe and nothing else is replaced (${label})`, async ({ page }) => {
    await page.setViewportSize({ width, height: 850 });
    const fits = () => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth);
    const name = `recipe-pg-${label}`;

    await page.goto(new URL('/stacks/new', base).href);
    await page.getByRole('group', { name: 'Start from' }).getByRole('button', { name: 'From a recipe' }).click();
    await page.getByRole('link', { name: 'Use PostgreSQL' }).click();
    await expect(page.getByRole('heading', { level: 1 })).toHaveText('PostgreSQL');
    expect(await fits()).toBe(true);

    await expect(page.getByLabel('Local port')).toHaveValue('5432');
    await page.getByLabel('Stack name').fill(name);
    await page.getByRole('button', { name: 'Create stack' }).click();
    await expect(page).toHaveURL(new URL(`/stacks/${name}/edit?secret=pg-password`, base).href);
    await expect(page.getByRole('status').filter({ hasText: 'before you deploy it' })).toContainText('pg-password');
    await expect(page.getByRole('link', { name: 'inputs.pkl' })).toBeVisible();
    expect(await fits()).toBe(true);

    // The same name again is refused on the form.
    await page.goto(new URL('/recipe-stacks/postgres', base).href);
    await page.getByLabel('Stack name').fill(name);
    await page.getByRole('button', { name: 'Create stack' }).click();
    await expect(page.locator('#recipe-stack-result')).toContainText('already exists');
  });
}

test('the Recipes page shows ready-made stacks and building blocks', async ({ page }) => {
  await page.goto(new URL('/recipes', base).href);
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Recipes');
  await expect(page.getByRole('table', { name: 'Ready-made stacks' }).getByRole('link')).toHaveCount(3);
  const blocks = page.getByRole('table', { name: 'Building blocks', exact: true });
  await expect(blocks).toBeVisible();
  await expect(blocks.locator('time[data-relative]').first()).toHaveAttribute('title', /UTC|\d/);
});
