const { test, expect } = require('@playwright/test');
const base = process.env.BRINE_FIXTURE_BASE_URL;

test('local read-only inventory distinguishes attachment and independent engine usage signals', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 850 });
  await page.goto(new URL('/resources', base).href);
  await expect(page.getByRole('heading', { name: 'Networks & volumes' })).toBeVisible();
  const line = (list, name) => page.getByRole('region', { name: list }).locator('li[data-row]', { has: page.locator('b', { hasText: new RegExp(`^${name}$`) }) });
  const network = line('Networks', 'fixture-net');
  // One that is used has nothing to say until it is opened.
  await expect(network.locator('.ui-word')).toHaveCount(0);
  await network.locator('.ui-opens-row').click();
  await expect(network.locator('.ui-lines-more')).toContainText('grafana');
  await expect(network.locator('.ui-lines-more')).toContainText('192.0.2.0/24');
  await expect(line('Volumes', 'fixture-data').locator('.ui-word')).toHaveCount(0);
  await expect(line('Volumes', 'fixture-unused').locator('.ui-word')).toHaveText('probably unused');
  await expect(line('Volumes', 'fixture-unknown').locator('.ui-word')).toHaveText('use not known');
  await expect(page.getByRole('button', { name: 'Use not fully known' })).toBeVisible();
  await line('Volumes', 'fixture-unused').locator('.ui-opens-row').click();
  await expect(line('Volumes', 'fixture-unused')).toContainText('not proof that removing it is safe');
  await expect(page.getByRole('button', { name: /prune|remove|delete/i })).toHaveCount(0);
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
  // A volume named by the engine wraps on a phone.
  const fits = await line('Volumes', 'fixture-data').locator('.ui-lines-says b').evaluate(cell => {
    cell.textContent = 'a'.repeat(64);
    return document.querySelector('main').scrollWidth <= document.querySelector('main').clientWidth;
  });
  expect(fits).toBe(true);
  const reload = page.waitForResponse(r => new URL(r.url()).pathname === '/resources');
  await page.getByRole('link', { name: 'Refresh', exact: true }).click();
  const response = await reload;
  expect(response.headers()['cache-control']).toBe('no-store');
});
