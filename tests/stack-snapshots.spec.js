const { test, expect } = require('@playwright/test');

// Saved data against the rollback fixture's synthetic agent: "library" saves
// before an update and can restore, and a restore of "reports" failed. Nothing
// is applied here.
const base = process.env.BRINE_ROLLBACK_BASE_URL;
const overflow = page => page.evaluate(() => document.documentElement.scrollWidth - innerWidth);

// One sign-in for the file: the fixture limits them.
let cookies;
async function open(page, stack) {
  if (cookies) {
    await page.context().addCookies(cookies);
    await page.goto(`${base}/stacks/${stack}`);
    return;
  }
  await page.goto(`${base}/login?next=%2Fstacks%2F${stack}`);
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL(`**/stacks/${stack}`);
  cookies = await page.context().cookies();
}

test.describe.configure({ mode: 'serial' });

for (const theme of ['dark', 'light']) {
  for (const width of [390, 1440]) {
    test.describe(`${theme}, ${width}px`, () => {
      test.beforeEach(async ({ page }) => {
        await page.setViewportSize({ width, height: 900 });
        await page.addInitScript(value => localStorage.setItem('theme', value), theme);
      });

      test('a review lists the save and skips it only when asked', async ({ page }, info) => {
        await open(page, 'library');
        await page.locator('#host-plan-button').click();
        const review = page.locator('[data-host-review]');
        await expect(review.locator('[data-host-snapshots]')).toContainText('web is stopped for it, for at most');
        await expect(review.locator('[data-host-skip-warning]')).toHaveCount(0);
        const skip = review.getByRole('checkbox', { name: 'Update web without saving it' });
        await expect(skip).not.toBeChecked();
        expect(await overflow(page)).toBeLessThanOrEqual(0);
        await review.screenshot({ path: info.outputPath('save.png') });
        await skip.check();
        await expect(review.locator('[data-host-skip-warning]')).toContainText('without a save');
        await expect(skip).toBeChecked();
      });

      test('a restore from the list is reviewed and needs the name', async ({ page }, info) => {
        await open(page, 'library');
        await page.getByRole('tab', { name: 'History' }).click();
        // Opening the tab reads the list again, which replaces it.
        await page.waitForLoadState('networkidle');
        const list = page.locator('[data-snapshot-list]');
        await expect(list.locator('[data-snapshot]')).toHaveCount(2);
        await expect(list).toContainText('Safety copy');
        await expect(list).toContainText('still stored');
        expect(await overflow(page)).toBeLessThanOrEqual(0);
        await list.screenshot({ path: info.outputPath('saved.png') });
        await list.getByRole('button', { name: 'Restore data' }).first().click();
        const review = page.locator('[data-host-review]');
        await expect(review.locator('[data-snapshot-step="restore"]')).toContainText('Everything written after that time is lost');
        await expect(review.locator('[data-snapshot-step="save"]')).toContainText('Safety copy of web');
        await expect(review.locator('input[name="confirm"]')).toBeVisible();
        await expect(review.locator('[data-host-redeploys]')).toContainText('This deploys the whole stack from the');
        await expect(review.locator('[data-host-apply-button]')).toContainText('Restore data on');
        expect(await overflow(page)).toBeLessThanOrEqual(0);
        await review.screenshot({ path: info.outputPath('restore.png') });
      });

      test('unknown data offers three ways on', async ({ page }, info) => {
        await open(page, 'reports');
        const banner = page.locator('[data-data-unknown="web"]');
        await expect(banner).toContainText('web is down: its data is unknown');
        await expect(banner.getByRole('button')).toHaveText([/Retry the restore/, /Restore the safety copy/, /Use the data as it is/]);
        expect(await overflow(page)).toBeLessThanOrEqual(0);
        await banner.screenshot({ path: info.outputPath('unknown.png') });
        await page.goto(`${base}/attention`);
        await expect(page.locator('main')).toContainText('data is unknown');
        expect(await overflow(page)).toBeLessThanOrEqual(0);
      });
    });
  }
}
