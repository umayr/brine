const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

// CPU and memory of a stack's services, on the fixture whose stacks deploy
// through a synthetic agent. It is read only while the Overview shows.
const base = process.env.BRINE_LOCAL_DEPLOY_BASE_URL;
test.skip(!base, 'Local deploy fixture required');

for (const width of [1440, 390]) {
  test(`usage is read only for the tab on screen (${width}px)`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    let asked = 0;
    page.on('request', request => { if (request.url().endsWith('/usage')) asked++; });
    await page.goto(base + `${stackPath('observability')}?tab=compose`);
    await page.waitForTimeout(2500);
    expect(asked, 'nothing is read while the tab is hidden').toBe(0);
    await page.getByRole('tab', { name: 'Overview' }).click();
    const row = page.locator('[data-usage-service="grafana"]');
    await expect(row.locator('[data-usage="cpu"]')).toContainText('%');
    await expect(row.locator('[data-usage="memory"]')).toHaveText(/B$/);
    expect(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)).toBeLessThanOrEqual(1);
    await page.getByRole('tab', { name: 'Compose' }).click();
    const before = asked;
    await page.waitForTimeout(7000);
    expect(asked, 'reading stops with the tab').toBe(before);
  });
}
