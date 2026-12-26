const { test, expect } = require('@playwright/test');
const base = process.env.BRINE_FIXTURE_BASE_URL;

const field = (panel, name) => panel.getByText(name, { exact: true }).locator('..').locator('dd');

test('local metrics load only when visible, respect manual mode and say zero and leave out what the engine did not report', async ({ page }) => {
  await page.clock.install();
  await page.setViewportSize({ width: 390, height: 320 });
  await page.addInitScript(() => localStorage.setItem('brine-live-updates', JSON.stringify({ enabled: false, interval: 5 })));
  // The panel starts far below the screen.
  await page.addInitScript(() => {
    const sheet = new CSSStyleSheet();
    sheet.replaceSync('.cd > .ui-head { margin-bottom: 60rem; }');
    document.adoptedStyleSheets = [sheet];
  });
  let reads = 0;
  page.on('request', r => { if (/\/web\/containers\/[^/]+\/metrics$/.test(new URL(r.url()).pathname)) reads++; });
  await page.goto(new URL('/containers/grafana', base).href);
  const panel = page.locator('#container-metrics-panel');
  await expect(panel).not.toBeInViewport();
  await page.clock.fastForward(6000);
  expect(reads).toBe(0);
  await panel.scrollIntoViewIfNeeded();
  await expect(field(panel, 'CPU')).toHaveText('0.00%');
  await expect(field(panel, 'Memory')).toHaveText('120.6 KB');
  await expect(field(panel, 'Memory')).toHaveAttribute('title', '123456 B');
  await expect(field(panel, 'Received')).toHaveText('0 B');
  for (const name of ['Limit', 'Sent']) await expect(panel.getByText(name, { exact: true })).toHaveCount(0);
  await page.clock.fastForward(6000);
  expect(reads).toBe(1);
  const next = page.waitForResponse(r => /\/metrics$/.test(new URL(r.url()).pathname));
  await panel.getByRole('button', { name: 'Refresh metrics' }).click();
  await next;
  expect(reads).toBe(2);
});

test('metrics label stale engine data and do not present old data after a failed refresh', async ({ page }) => {
  await page.goto(new URL('/containers/prometheus', base).href);
  const panel = page.locator('#container-metrics-panel');
  await panel.scrollIntoViewIfNeeded();
  await expect(panel.getByText('Out of date', { exact: true })).toBeVisible();
  await page.route('**/web/containers/*/metrics', route => route.abort());
  await panel.getByRole('button', { name: 'Refresh metrics' }).click();
  await expect(panel.getByRole('alert')).toContainText('Metrics not readable');
  await expect(panel.getByText('0.00%', { exact: true })).toHaveCount(0);
});
