const { test, expect } = require('@playwright/test');
const base = process.env.BRINE_FIXTURE_BASE_URL;

test('log viewer bounds lines and keeps reload paused', async ({ page }) => {
  await page.addInitScript(() => {
    window.logConnections = 0;
    window.EventSource = class {
      static CLOSED = 2;
      constructor() { window.logConnections++; this.readyState = 1; }
      addEventListener() {}
      close() { this.readyState = 2; }
    };
  });
  await page.goto(new URL('/containers/grafana', base).href);
  await page.evaluate(() => { for (let i = 0; i < 1001; i++) appendLog(`<div class="log-line">line ${i}</div>`); });
  await expect(page.locator('#log-container .log-line')).toHaveCount(1000);
  await expect(page.locator('#log-container .log-line').first()).toHaveText('line 1');
  await page.locator('#log-filter').fill('line 1000');
  await expect(page.locator('#log-container .log-line').last()).toBeVisible();
  await page.locator('#follow-toggle').uncheck();
  await page.getByRole('button', { name: 'reload', exact: true }).click();
  await page.locator('#tail-select').selectOption('500');
  await expect(page.locator('#log-status')).toContainText('paused');
  expect(await page.evaluate(() => window.logConnections)).toBe(1);
  await page.locator('#follow-toggle').check();
  expect(await page.evaluate(() => window.logConnections)).toBe(2);
});
