const { test, expect } = require('@playwright/test');
const base = process.env.BRINE_FIXTURE_BASE_URL;

test('local read-only inventory distinguishes attachment and independent engine usage signals', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 850 });
  await page.goto(new URL('/resources', base).href);
  await expect(page.getByRole('heading', { name: 'Networks & volumes' })).toBeVisible();
  const networks = page.getByRole('table', { name: 'Networks' });
  const volumes = page.getByRole('table', { name: 'Volumes' });
  await expect(networks.getByRole('row').filter({ hasText: 'fixture-net' })).toContainText(/192\.0\.2\.0\/24\s*grafana\s*may be incomplete\s*None reported\s*Not flagged/);
  await expect(volumes.getByRole('row').filter({ hasText: 'fixture-data' })).toContainText('Not flagged');
  await expect(volumes.getByRole('row').filter({ hasText: 'fixture-unused' })).toContainText('Unused candidate');
  await expect(volumes.getByRole('row').filter({ hasText: 'fixture-unknown' })).toContainText('Unavailable');
  await expect(page.getByText('Container attachment information is incomplete or unavailable.')).toBeVisible();
  await expect(page.getByText('An unused candidate is not necessarily safe to remove.', { exact: false })).toBeVisible();
  await expect(page.getByRole('button', { name: /prune|remove|delete/i })).toHaveCount(0);
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
  // A volume named by the engine wraps on a phone.
  const fits = await volumes.locator('th[scope="row"]').first().evaluate(cell => {
    cell.textContent = 'a'.repeat(64);
    return document.querySelector('main').scrollWidth <= document.querySelector('main').clientWidth;
  });
  expect(fits).toBe(true);
  const reload = page.waitForResponse(r => new URL(r.url()).pathname === '/resources');
  await page.getByRole('link', { name: 'Refresh inventory' }).click();
  const response = await reload;
  expect(response.headers()['cache-control']).toBe('no-store');
});
