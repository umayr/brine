const { test, expect } = require('@playwright/test');

// This machine's row on the Hosts page, on the fixture without sign-in.
const base = process.env.BRINE_FIXTURE_BASE_URL;
test.skip(!base, 'Read-only fixture required');

for (const theme of ['dark', 'light']) {
  for (const [label, width] of [['desktop', 1440], ['mobile', 390]]) {
    test(`this machine is the first host, with its engine, socket and state: ${theme} ${label}`, async ({ page }, testInfo) => {
      await page.addInitScript(t => localStorage.setItem('theme', t), theme);
      await page.setViewportSize({ width, height: 850 });
      await page.goto(base + '/hosts');
      await expect(page.locator('html')).toHaveAttribute('data-theme', theme);
      await expect(page.getByRole('heading', { name: /^Hosts/, level: 1 })).toBeVisible();
      await expect(page.getByRole('navigation', { name: 'Main navigation', exact: true }).getByRole('link', { name: 'Hosts', exact: true })).toHaveAttribute('aria-current', 'page');
      const row = page.locator('tr[data-host]').first();
      await expect(row).toContainText('This machine');
      await expect(row).toContainText('Docker');
      await expect(row.locator('.hosts-socket')).toContainText('unused.sock');
      await expect(row.locator('.ui-badge')).toBeVisible();
      await expect(row.getByRole('link', { name: 'Containers' })).toBeVisible();
      await expect(page.locator('#hosts-pairing-off')).toContainText('Pairing needs sign-in');
      await expect(page.getByRole('button', { name: 'Add host' })).toHaveCount(0);
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
      await page.screenshot({ path: testInfo.outputPath(`hosts-${theme}-${label}.png`), fullPage: true });
    });
  }
}

test('the palette reaches Hosts and Enter on this machine opens its containers', async ({ page }) => {
  await page.goto(base + '/');
  await page.keyboard.press('ControlOrMeta+k');
  await page.locator('#palette-input').fill('hosts');
  await page.keyboard.press('Enter');
  await expect(page).toHaveURL(base + '/hosts');
  await page.waitForLoadState('load');
  await page.keyboard.press('j');
  await expect(page.locator('tr[data-host]').first()).toHaveAttribute('aria-selected', 'true');
  await page.keyboard.press('Enter');
  await expect(page).toHaveURL(base + '/containers');
});
