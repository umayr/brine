const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

const base = process.env.BRINE_FIXTURE_BASE_URL;

test('shared variables have their own navigation and stack panel shows inheritance', async ({ page }) => {
  await page.goto(`${base}/variables`);
  await expect(page.getByRole('heading', { name: 'Variables', exact: true })).toBeVisible();
  await expect(page.getByRole('navigation', { name: 'Settings sections' }).getByRole('link', { name: 'Variables', exact: true })).toHaveAttribute('aria-current', 'page');
  await expect(page.getByRole('navigation', { name: 'Main navigation' }).getByRole('link', { name: 'Settings', exact: true })).toHaveAttribute('aria-current', 'page');
  await expect(page.getByText('APP_DOMAIN', { exact: true })).toBeVisible();
  await expect(page.getByRole('textbox', { name: 'APP_DOMAIN' })).toHaveValue('example.test');
  await page.goto(`${base}${stackPath('homepage')}?tab=variables`);
  const panel = page.locator('#variables');
  await expect(panel.getByRole('heading', { name: 'Variables' })).toBeVisible();
  await expect(panel.getByText('Shared: example.test')).toBeVisible();
  await expect(panel.getByText('TIMEZONE')).toBeVisible();
  const inherited = panel.getByRole('textbox', { name: 'Shared value for TIMEZONE' });
  const override = panel.getByRole('textbox', { name: 'Value for APP_DOMAIN' });
  await expect(inherited).toBeDisabled();
  await expect(inherited).toHaveValue('UTC');
  await expect(override).toHaveValue('homepage.example.test');
  const rows = panel.locator('.variables-row');
  await expect(rows.first()).toContainText('TIMEZONE');
  await expect(rows.first().getByRole('button')).toHaveCount(0);
  await expect(rows.nth(1)).toContainText('APP_DOMAIN');
  const inheritedBox = await inherited.boundingBox();
  const overrideBox = await override.boundingBox();
  expect(Math.abs(inheritedBox.x - overrideBox.x)).toBeLessThan(1);
  expect(Math.abs(inheritedBox.width - overrideBox.width)).toBeLessThan(1);
  const saveBox = await panel.getByRole('button', { name: 'Save APP_DOMAIN' }).boundingBox();
  const removeBox = await panel.getByRole('button', { name: 'Delete stack value for APP_DOMAIN' }).boundingBox();
  expect(Math.abs(saveBox.y - removeBox.y)).toBeLessThan(1);
  await expect(page.locator('[data-stack-action]').first()).toHaveText(/Plan/);
  await page.goto(`${base}/settings`);
  await expect(page.getByRole('link', { name: 'Shared variables' })).toHaveCount(0);
});

test('stack panel uses the updated stylesheet even if the old URL is stale', async ({ page }) => {
  await page.route('**/static/vendor/brine.css*', async route => {
    const url = new URL(route.request().url());
    if (!url.search) return route.fulfill({ status: 200, contentType: 'text/css', body: '/* stale stylesheet */' });
    return route.continue();
  });
  await page.goto(`${base}${stackPath('homepage')}?tab=variables`);
  const href = await page.locator('link[rel="stylesheet"][href*="/static/vendor/brine.css"]').getAttribute('href');
  expect(new URL(href, base).search).not.toBe('');
  const panel = page.locator('#variables');
  await expect(panel.locator('.stack-section-head')).toHaveCSS('display', 'flex');
  await expect(panel.locator('.variables-add')).toHaveCSS('display', 'grid');
});

test('variable controls fit a narrow viewport', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(`${base}${stackPath('homepage')}?tab=variables`);
  await expect(page.locator('#variables')).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
  await page.goto(`${base}/variables`);
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
});

test('a long variable name wraps at its underscores without sideways scrolling', async ({ page }) => {
  for (const width of [1440, 390]) {
    await page.setViewportSize({ width, height: 844 });
    await page.goto(`${base}${stackPath('homepage')}?tab=variables`);
    const name = page.locator('.variables-name code', { hasText: 'DATABASE_CONNECTION_POOL_MAX_SIZE' });
    await expect(name).toBeVisible();
    // The break points sit after each underscore, so the name can wrap there.
    expect(await name.evaluate(el => el.querySelectorAll('wbr').length)).toBe(4);
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
  }
});

test('deleting a variable asks first and names who loses it', async ({ page }) => {
  let posts = 0;
  await page.route('**/variables', route => {
    if (route.request().method() !== 'POST') return route.continue();
    posts++;
    return route.fulfill({ status: 200, contentType: 'text/html', body: 'posted' });
  });
  const dialog = page.locator('#confirm-modal');
  await page.goto(`${base}/variables`);
  const shared = page.getByRole('button', { name: 'Delete APP_DOMAIN' });
  await shared.click();
  await expect(dialog).toContainText('APP_DOMAIN');
  await expect(dialog).toContainText('Stacks that lose it:');
  await expect(dialog).not.toContainText('homepage');
  await dialog.getByRole('button', { name: 'Cancel' }).click();
  await expect(shared).toBeFocused();
  expect(posts).toBe(0);
  await page.goto(`${base}${stackPath('homepage')}?tab=variables`);
  await page.getByRole('button', { name: 'Delete stack value for APP_DOMAIN' }).click();
  await expect(dialog).toContainText('Delete the value of APP_DOMAIN for homepage?');
  await expect(dialog).toContainText('homepage then uses the shared value.');
  expect(posts).toBe(0);
  const sent = page.waitForRequest(r => r.method() === 'POST' && r.url().endsWith(`${stackPath('homepage')}/variables`));
  await dialog.getByRole('button', { name: /^Delete / }).click();
  expect((await sent).postData()).toContain('action=delete');
});
