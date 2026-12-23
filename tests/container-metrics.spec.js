const { test, expect } = require('@playwright/test');
const base = process.env.BRINE_FIXTURE_BASE_URL;

const field = (panel, name) => panel.getByText(name, { exact: true }).locator('..').locator('dd');

test('local metrics load only when visible, respect manual mode and distinguish zero from unavailable', async ({ page }) => {
  await page.clock.install();
  await page.setViewportSize({ width: 390, height: 320 });
  await page.addInitScript(() => localStorage.setItem('brine-live-updates', JSON.stringify({ enabled: false, interval: 5 })));
  let reads = 0;
  page.on('request', r => { if (/\/web\/containers\/[^/]+\/metrics$/.test(new URL(r.url()).pathname)) reads++; });
  await page.goto(new URL('/containers/grafana', base).href);
  const panel = page.getByRole('region', { name: 'Live resource usage' });
  await expect(panel).not.toBeInViewport();
  await page.clock.fastForward(6000);
  expect(reads).toBe(0);
  await panel.scrollIntoViewIfNeeded();
  await expect(field(panel, 'CPU')).toHaveText('0.00%');
  await expect(field(panel, 'Health')).toHaveText('healthy');
  await expect(field(panel, 'Restarts')).toHaveText('0');
  await expect(field(panel, 'Memory used')).toHaveText('120.6 KB (123456 B)');
  await expect(field(panel, 'Memory limit')).toHaveText('Unavailable');
  await expect(field(panel, 'Network received (total)')).toHaveText('0 B');
  await expect(field(panel, 'Network sent (total)')).toHaveText('Unavailable');
  await page.clock.fastForward(6000);
  expect(reads).toBe(1);
  const next = page.waitForResponse(r => /\/metrics$/.test(new URL(r.url()).pathname));
  await panel.getByRole('button', { name: 'Refresh metrics' }).click();
  await next;
  expect(reads).toBe(2);
});

test('metrics label stale engine data and do not present old data after a failed refresh', async ({ page }) => {
  await page.goto(new URL('/containers/prometheus', base).href);
  const panel = page.getByRole('region', { name: 'Live resource usage' });
  await panel.scrollIntoViewIfNeeded();
  await expect(panel.getByText('Stale sample or unreliable engine clock.', { exact: false })).toBeVisible();
  await page.route('**/web/containers/*/metrics', route => route.abort());
  await panel.getByRole('button', { name: 'Refresh metrics' }).click();
  await expect(panel.getByRole('alert')).toContainText('Container metrics are unavailable');
  await expect(panel.getByText('0.00%', { exact: true })).toHaveCount(0);
});
