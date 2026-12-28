const { test, expect } = require('@playwright/test');

for (const [path, value] of [['/recipes/new', ''], ['/recipes/simple-web-service/edit', 'Simple Web Service']]) {
  test(`the visible Name label names and focuses the textbox on ${path}`, async ({ page }) => {
    await page.goto(new URL(path, process.env.BRINE_FIXTURE_BASE_URL).href);
    const label = page.locator('label').filter({ hasText: /^Name$/ });
    await expect(label).toBeVisible();
    const name = page.getByRole('textbox', { name: 'Name', exact: true });
    await expect(name).toHaveValue(value);
    await label.click();
    await expect(name).toBeFocused();
  });
}

for (const { label, saved } of [
  { label: 'Category', saved: 'Web' },
  { label: 'Description', saved: 'Single HTTP service with port mapping' },
]) {
  for (const [path, value] of [['/recipes/new', ''], ['/recipes/simple-web-service/edit', saved]]) {
    test(`the visible ${label} label names and focuses the textbox on ${path}`, async ({ page }) => {
      await page.goto(new URL(path, process.env.BRINE_FIXTURE_BASE_URL).href);
      const visibleLabel = page.locator('label').filter({ hasText: new RegExp(`^${label}$`) });
      await expect(visibleLabel).toBeVisible();
      const field = page.getByRole('textbox', { name: label, exact: true });
      await expect(field).toHaveValue(value);
      await visibleLabel.click();
      await expect(field).toBeFocused();
    });
  }
}

for (const enhanced of [true, false]) {
  test(`the ${enhanced ? 'enhanced' : 'fallback'} snippet body is named for what it is`, async ({ page }) => {
    if (!enhanced) await page.route('**/static/vendor/editor.js*', route => route.abort());
    await page.goto(new URL('/recipes/new', process.env.BRINE_FIXTURE_BASE_URL).href);
    const body = page.locator(enhanced ? '.cm-content' : '#recipe-body');
    await expect(body).toBeVisible();
    await expect(body).toHaveAccessibleName('Pkl fragment');
    await body.focus();
    await expect(body).toBeFocused();
    if (enhanced) await expect(page.locator('#recipe-body')).toBeHidden();
  });
}

test('the populated building blocks list has an accessible name', async ({ page }) => {
  await page.goto(new URL('/recipes', process.env.BRINE_FIXTURE_BASE_URL).href);
  await expect(page.locator('#recipes-body')).toHaveAccessibleName('Building blocks');
  await expect(page.locator('#recipe-simple-web-service > a')).toHaveText('Simple Web Service');
});

test('a block opens from its name, and Delete is in its opened row, by keyboard', async ({ page }) => {
  await page.goto(new URL('/recipes', process.env.BRINE_FIXTURE_BASE_URL).href);
  for (const slug of ['simple-web-service', 'postgresql-database']) {
    await expect(page.locator(`#recipe-${slug} > a`)).toHaveAttribute('href', `/recipes/${slug}/edit`);
  }
  const row = page.locator('#recipe-simple-web-service');
  const remove = row.locator('[data-delete-recipe]');
  await expect(remove).toBeHidden();
  const name = row.locator(':scope > a');
  await name.focus();
  await page.keyboard.press('Tab');
  await expect(row.locator('.ui-opens')).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(remove).toBeVisible();
  await expect(remove).toHaveAccessibleName('Delete Simple Web Service');
  // Past the time, which shows the exact one.
  await page.keyboard.press('Tab');
  await page.keyboard.press('Tab');
  await expect(remove).toBeFocused();
  // It asks first, and leaving the question deletes nothing.
  await page.keyboard.press('Enter');
  await expect(page.locator('#confirm-modal')).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(row).toBeVisible();
  await name.press('Enter');
  await expect(page).toHaveURL(/\/recipes\/simple-web-service\/edit$/);
});
