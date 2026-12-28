const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

// Preflight checks, and going back to an earlier version, on this machine
// against the rollback fixture's synthetic agent. "library" has two deploys
// there, and a plan of its source fails a check.
const base = process.env.BRINE_ROLLBACK_BASE_URL;
const overflow = page => page.evaluate(() => document.documentElement.scrollWidth - innerWidth);

// One sign-in for the file: the fixture limits them, and the rollback spec
// signs in to it too.
let cookies;
async function open(page) {
  if (cookies) {
    await page.context().addCookies(cookies);
    await page.goto(`${base}${stackPath('library')}`);
    return;
  }
  await page.goto(`${base}/login?next=%2Fstacks%2Flocal%2Flibrary`);
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL(`**${stackPath('library')}`);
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

      test('a failed preflight check says what to fix and disables the deploy', async ({ page }, info) => {
        await open(page);
        await page.locator('#host-plan-button').click();
        const review = page.locator('[data-host-review]');
        await expect(review.locator('[data-host-checks]')).toContainText('To fix: stop what listens on it');
        await expect(review.locator('[data-host-apply-button]')).toBeDisabled();
        expect(await overflow(page)).toBeLessThanOrEqual(0);
        await review.screenshot({ path: info.outputPath('checks.png') });
      });

      test('an earlier version is reviewed as not restoring data', async ({ page }, info) => {
        await open(page);
        const more = page.locator('.stack-more-tabs > summary'); if (await more.isVisible()) await more.click();
        await page.locator('[data-more-tab="History"]:visible, [role="tab"]#tab-History:visible').first().click();
        const back = page.locator('#stack-host-history').getByRole('button', { name: /^Go back to / });
        await expect(back.first()).toBeVisible();
        expect(await overflow(page)).toBeLessThanOrEqual(0);
        // A record is one line until it is opened, by keyboard too.
        const record = page.locator('#stack-host-history [data-host-record]').last();
        const table = record.locator('.stack-record-more');
        await expect(table).toBeHidden();
        await record.getByRole('button').first().press('Enter');
        await expect(table).toBeVisible();
        expect(await overflow(page)).toBeLessThanOrEqual(0);
        await page.locator('#stack-host-history').screenshot({ path: info.outputPath('history.png') });
        await back.last().click();
        const review = page.locator('[data-host-review]');
        // With volumes, the data warning says it once; the other banner does not repeat it.
        await expect(review.locator('[data-host-go-back]')).not.toContainText('not data');
        await expect(review.locator('[data-host-go-back-data]')).toContainText('Data is not restored');
        await expect(review.locator('[data-host-go-back-data]')).toContainText('volumes or bind mounts');
        await expect(review.locator('[data-host-apply-button]')).toBeEnabled();
        expect(await overflow(page)).toBeLessThanOrEqual(0);
        await review.screenshot({ path: info.outputPath('go-back.png') });
      });
    });
  }
}

// Last, as it changes what the fixture's stack runs.
test('going back is applied and the stack says an earlier version runs', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 900 });
  await open(page);
  const more = page.locator('.stack-more-tabs > summary'); if (await more.isVisible()) await more.click();
  await page.locator('[data-more-tab="History"]:visible, [role="tab"]#tab-History:visible').first().click();
  await page.locator('#stack-host-history').getByRole('button', { name: /^Go back to / }).last().click();
  const review = page.locator('[data-host-review]'), outcome = page.locator('#stack-deploy [data-host-outcome]');
  const again = page.getByRole('button', { name: 'Plan again' });
  // The image updates spec writes to this stack too, which makes a plan out of date.
  await expect(async () => {
    if (await again.isVisible()) await again.click();
    await review.locator('[data-host-apply-button]').click({ timeout: 2000 });
    await expect(outcome).toBeVisible({ timeout: 3000 });
  }).toPass({ timeout: 20000 });
  await expect(outcome).toHaveText('Went back to revision a1b2c3d');
  await page.reload();
  await expect(page.locator('#stack-earlier-version')).toContainText('revision a1b2c3d');
  expect(await overflow(page)).toBeLessThanOrEqual(0);
});
