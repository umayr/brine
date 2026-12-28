const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

// The fixture that lets a stack be created from a form.
const base = process.env.BRINE_RECIPES_BASE_URL;

for (const [label, width, theme] of [['desktop', 1280, 'light'], ['narrow', 390, 'dark']]) {
  test(`a stack is made from an app by keyboard (${label})`, async ({ page }) => {
    await page.setViewportSize({ width, height: 850 });
    await page.emulateMedia({ colorScheme: theme });
    const fits = () => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth);
    const name = `catalog-kuma-${label}`;
    const apps = page.getByRole('group', { name: 'Apps' });
    const tile = app => apps.getByRole('button', { name: app });

    await page.goto(new URL('/stacks/new', base).href);
    await expect(page.getByRole('heading', { level: 1 })).toHaveText('New stack');
    // Twelve apps and three ready-made stacks, each with a mark of its own.
    await expect(apps.getByRole('button')).toHaveCount(15);
    await expect(apps.locator('.new-app-icon svg')).toHaveCount(15);
    expect(await fits()).toBe(true);

    await page.keyboard.press('/');
    await page.keyboard.type('kuma');
    await expect(apps.getByRole('button')).toHaveCount(1);
    await tile(/^Uptime Kuma/).press('Enter');
    const more = page.getByRole('button', { name: 'Name, port' });
    await more.press('Enter');
    await expect(apps.getByLabel('Port')).toHaveValue('3001');
    expect(await fits()).toBe(true);
    await apps.getByLabel('Name', { exact: true }).fill(name);
    await apps.getByLabel('Port').press('Enter');
    await expect(page).toHaveURL(new URL(stackPath(name), base).href);

    // The same name again is refused under its entry, which opens and keeps what was typed.
    await page.goto(new URL('/stacks/new', base).href);
    await tile(/^Uptime Kuma/).click();
    await more.click();
    await apps.getByLabel('Name', { exact: true }).fill(name);
    await more.click();
    await page.locator('[data-create-submit]:visible').click();
    const entry = apps.getByLabel('Name', { exact: true });
    await expect(entry).toBeFocused();
    await expect(entry).toHaveAttribute('aria-invalid', 'true');
    await expect(entry).toHaveAccessibleDescription(/already exists/);
    await expect(entry).toHaveValue(name);

    // One form is open at a time, and each fits the width.
    for (const app of [/^Miniflux/, /^n8n/, /^Paperless/]) {
      await tile(app).click();
      await expect(apps.locator('form:visible')).toHaveCount(1);
      expect(await fits(), String(app)).toBe(true);
    }
    await tile(/^Paperless/).click();
    await expect(apps.locator('form:visible')).toHaveCount(0);

    await page.getByRole('searchbox', { name: 'Search apps' }).fill('no such app');
    await expect(page.getByText('No app like this.')).toBeVisible();
    await page.goto(new URL('/settings/catalogs', base).href);
    expect(await fits()).toBe(true);
  });
}

test('what is missing is said under the entry, and a form that could not be read can be read again', async ({ page }) => {
  await page.goto(new URL('/stacks/new', base).href);
  const tile = page.getByRole('button', { name: /^Paperless/ });
  await page.route('**/web/catalog/brine/paperless-ngx', route => route.abort(), { times: 1 });
  await tile.click();
  await expect(page.getByRole('alert').filter({ hasText: 'Not read' })).toBeVisible();
  await tile.click();
  await tile.click();
  // It cannot store secrets here: it says so and asks for no password.
  await expect(page.getByRole('status').filter({ hasText: 'Cannot store secrets' })).toBeVisible();
  await expect(page.locator('#new-apps [type="password"]')).toHaveCount(0);
  const more = page.getByRole('button', { name: /^Name, / });
  await more.click();
  await page.locator('#new-apps').getByLabel('Name', { exact: true }).fill('');
  await more.click();
  let posts = 0;
  page.on('request', request => { if (request.method() === 'POST') posts++; });
  await page.locator('[data-create-submit]:visible').click();
  const entry = page.locator('#new-apps [aria-invalid="true"]:focus');
  await expect(entry).toHaveAccessibleDescription(/Needed/);
  await page.keyboard.type('x');
  await expect(entry).toHaveCount(0);
  expect(posts).toBe(0);
});
