const { test, expect } = require('@playwright/test');

// The fixture that lets a stack be created from a form.
const base = process.env.BRINE_RECIPES_BASE_URL;

for (const [label, width] of [['desktop', 1280], ['narrow', 390]]) {
  test(`a stack is made from a catalog app by keyboard (${label})`, async ({ page }) => {
    await page.setViewportSize({ width, height: 850 });
    const fits = () => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth);
    const name = `catalog-kuma-${label}`;

    await page.goto(new URL('/stacks/new', base).href);
    await page.getByRole('link', { name: 'choose an app from the catalog' }).click();
    await expect(page.getByRole('table', { name: 'Apps' }).getByRole('link', { name: /^Use / })).toHaveCount(12);
    expect(await fits()).toBe(true);
    await page.getByRole('link', { name: 'Use Uptime Kuma from Brine' }).press('Enter');
    await expect(page.getByRole('heading', { level: 1 })).toHaveText('Uptime Kuma');
    await expect(page.getByLabel('Port')).toHaveValue('3001');
    expect(await fits()).toBe(true);

    await page.getByLabel('Stack name').fill(name);
    await page.getByLabel('Port').press('Enter');
    await expect(page).toHaveURL(new URL(`/stacks/${name}/edit`, base).href);

    // The same name again is refused on the form, which keeps what was typed.
    await page.goto(new URL('/catalog/brine/uptime-kuma', base).href);
    await page.getByLabel('Stack name').fill(name);
    await page.getByRole('button', { name: 'Create stack' }).click();
    await expect(page.locator('#catalog-result')).toContainText('already exists');
    await expect(page.getByLabel('Stack name')).toHaveValue(name);

    // Every other form and the Settings page fit the width.
    for (const path of ['/catalog/brine/miniflux', '/catalog/brine/n8n', '/catalog/brine/paperless-ngx', '/settings/catalogs']) {
      await page.goto(new URL(path, base).href);
      expect(await fits(), path).toBe(true);
    }
  });
}
