const { test, expect } = require('@playwright/test');
const fs = require('node:fs');
const path = require('node:path');

// Stop all and Bring back on a host's page, on the routines fixture
// (cmd/brine-fixture-hosts --containers --routines): three stacks of alpha run,
// and stopping them changes nothing.
const base = process.env.BRINE_ROUTINES_BASE_URL;
const password = process.env.BRINE_VISUAL_PASSWORD;
test.skip(!base || !password, 'Routines fixture required');

const shots = process.env.BRINE_SHOTS_DIR;
async function snap(page, name) { if (shots) { fs.mkdirSync(shots, { recursive: true }); await page.screenshot({ path: path.join(shots, name + '.png'), animations: 'disabled' }); } }
const noSideScroll = async page => expect(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)).toBeLessThanOrEqual(0);

test('Stop all lists what stops, then Bring back starts it, by keyboard', async ({ page }) => {
  await page.goto(new URL('/login', base).href);
  await page.getByLabel('Username').fill('admin');
  await page.getByLabel('Password').fill(password);
  await page.getByRole('button', { name: /sign in|log in/i }).click();
  await page.waitForURL(url => url.pathname !== '/login');
  await page.goto(new URL('/hosts', base).href);
  await page.locator('[data-row][data-name="alpha"] a[href^="/hosts/"]').last().click();
  await page.waitForURL(/\/hosts\/.+/);
  const host = page.url();

  const bar = page.locator('#host-maintenance');
  const dialog = page.locator('#host-stop-all-dialog');
  await page.locator('#host-stop-all').focus();
  await page.keyboard.press('Enter');
  await expect(dialog.locator('[data-stops] > li')).toHaveCount(3);
  await expect(dialog.locator('[data-leaves]')).toContainText('stopped');
  await page.keyboard.press('Escape');
  await expect(dialog).toBeHidden();
  await expect(page.locator('#host-stop-all')).toBeFocused();

  await page.keyboard.press('Enter');
  await page.locator('#host-stop-all-confirm').focus();
  await page.keyboard.press('Enter');
  await expect(bar.locator('#host-maintenance-stop')).toBeVisible();
  await snap(page, 'stopping');
  await expect(bar.locator('#host-bring-back')).toBeVisible({ timeout: 15000 });
  await expect(bar).toContainText('3 stacks');
  await snap(page, 'stopped');

  for (const colorScheme of ['light', 'dark']) {
    await page.emulateMedia({ colorScheme });
    for (const width of [390, 1280]) {
      await page.setViewportSize({ width, height: 844 });
      await page.goto(host);
      await expect(bar.locator('#host-bring-back')).toBeVisible();
      await noSideScroll(page);
      await snap(page, `stopped-${colorScheme}-${width}`);
      await page.locator('#host-stop-all').click();
      await expect(dialog.locator('[data-leaves] > li').first()).toBeVisible();
      await noSideScroll(page);
      await snap(page, `confirm-${colorScheme}-${width}`);
      await page.keyboard.press('Escape');
    }
  }

  await bar.locator('#host-bring-back').focus();
  await page.keyboard.press('Enter');
  await expect(bar.locator('#host-maintenance-stop')).toBeVisible();
  await snap(page, 'starting');
  // The fixture never stops or starts documents: it stays, with its reason.
  await expect(bar).toContainText('1 stack,', { timeout: 15000 });
  await expect(bar.locator('li')).toHaveText(['documents: disk full']);
  await snap(page, 'left-over');
  await bar.locator('#host-maintenance-dismiss').focus();
  await page.keyboard.press('Enter');
  await expect(bar.locator('[role="status"]')).toHaveCount(0);
});
