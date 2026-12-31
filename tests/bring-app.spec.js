const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

// The fixture with another tool's Compose project, "shop", on this machine.
const base = process.env.BRINE_BRING_BASE_URL;

// What was brought in is not offered again, so the pass that makes the stack is
// the last one.
for (const [label, width, make] of [['narrow', 390, false], ['wide', 1280, true]]) {
  test(`a running app is brought in by keyboard: ${label}`, async ({ page }) => {
    await page.setViewportSize({ width, height: 850 });
    const fits = () => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth);
    const name = `shop-${label}`;

    await page.goto(new URL('/containers', base).href);
    const bring = page.getByRole('link', { name: 'Bring shop into Brine' });
    // On a phone the line has its actions once it is opened.
    await page.locator('#containers-body').getByRole('button', { name: /^shop/ }).press('Enter');
    await expect(bring).toBeVisible();
    expect(await fits()).toBe(true);
    await page.screenshot({ path: `test-results/bring-${label}-1.png`, fullPage: true });
    await bring.press('Enter');

    const result = page.locator('#bring-result');
    const editor = result.getByRole('textbox', { name: 'Contents of compose.pkl' });
    await expect(editor).toContainText('name = "shop"');
    await page.getByRole('textbox', { name: 'Stack name' }).fill(name);
    await expect(result).toBeHidden();
    await page.locator('#bring-refresh').press('Enter');
    await expect(editor).toContainText(`name = "${name}"`);
    await expect(result).toContainText('shop_data');
    await expect(result).toContainText('POSTGRES_PASSWORD');
    await expect(page.locator('body')).not.toContainText('synthetic-fixture-password');
    expect(await fits()).toBe(true);
    await page.screenshot({ path: `test-results/bring-${label}-2.png`, fullPage: true });

    if (!make) return;
    await result.locator('[data-create-submit]').press('Enter');
    await expect(page).toHaveURL(new RegExp(`${stackPath(name)}\\?brought=shop$`));
    const next = page.getByRole('status').filter({ hasText: 'Next: move the app over' });
    await expect(next).toContainText('tick Take over');
    expect(await fits()).toBe(true);
    await page.screenshot({ path: `test-results/bring-${label}-3.png`, fullPage: true });

    await page.goto(new URL('/containers', base).href);
    await expect(page.locator('#containers-body').getByRole('button', { name: /^shop/ })).toBeVisible();
    await expect(bring).toHaveCount(0);
  });
}
