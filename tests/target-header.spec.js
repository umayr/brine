const { test, expect } = require('@playwright/test');
const base = process.env.BRINE_DOWN_FIXTURE_BASE_URL;
test.skip(!base, 'Read-only fixture required');

for (const width of [320, 390, 1440]) {
  test(`an engine that does not work is named in the header, and why, at ${width}px`, async ({ page }, testInfo) => {
    await page.setViewportSize({ width, height: 850 });
    await page.goto(base + '/stacks');
    const engine = page.locator('.ui-shell').getByRole('button', { name: /(Unavailable|Unknown)\s*(docker|podman)/ });
    const why = page.locator('#shell-engine');
    await expect(why).toBeHidden();
    await engine.press('Enter');
    await expect(why).toContainText('Socket:');
    // A long socket must wrap rather than be hidden by the shell.
    await why.locator('.ui-mono').evaluate(el => { el.textContent = '/a-very-long-synthetic-socket-path/'.repeat(5); });
    const rect = await why.boundingBox();
    expect(rect.x).toBeGreaterThanOrEqual(0);
    expect(rect.x + rect.width).toBeLessThanOrEqual(width);
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBeTruthy();
    await page.screenshot({ path: testInfo.outputPath('target-expanded.png') });
    await engine.press('Escape');
    await expect(why).toBeHidden();
    await expect(engine).toBeFocused();
  });
}
