const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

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
    await page.goto(`${base}${stackPath(stack)}`);
    return;
  }
  await page.goto(`${base}/login?next=%2Fstacks%2Flocal%2F${stack}`);
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL(`**${stackPath(stack)}`);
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

      test('a review lists what it deletes, and deletes nothing once turned off', async ({ page }, info) => {
        await open(page, 'library');
        await page.locator('#host-plan-button').click();
        const review = page.locator('[data-host-review]');
        const removals = review.locator('[data-host-removals]');
        await expect(removals.locator('[data-removal]')).toHaveCount(2);
        await expect(removals).toContainText('Tried before without success');
        await expect(removals).toContainText('1 more of web waits for a later deploy');
        await expect(removals.locator('[data-removal-why]')).toContainText('saved with other mounts');
        await expect(review.locator('[data-host-removal-warning]')).toContainText('cannot be undone');
        await expect(review.locator('[data-host-checks]')).toContainText('checked when deploying');
        expect(await overflow(page)).toBeLessThanOrEqual(0);
        await review.screenshot({ path: info.outputPath('removals.png') });
        const choice = review.getByRole('checkbox', { name: 'Delete expired snapshots after this succeeds' });
        await expect(choice).toBeChecked();
        await choice.uncheck();
        await expect(removals.locator('[data-removal]')).toHaveCount(0);
        await expect(removals).toContainText('This deletes none.');
        await expect(review.locator('[data-host-removal-warning]')).toHaveCount(0);
        await expect(choice).not.toBeChecked();
        // Another choice on the review keeps it off.
        await review.getByRole('checkbox', { name: 'Update web without saving it' }).check();
        await expect(review.locator('[data-host-skip-warning]')).toBeVisible();
        await expect(choice).not.toBeChecked();
      });

      test('a removal with no known end stays visible and cannot be acknowledged', async ({ page }, info) => {
        await open(page, 'library');
        const more = page.locator('.stack-more-tabs > summary'); if (await more.isVisible()) await more.click();
        await page.locator('[data-more-tab="History"]:visible, [role="tab"]#tab-History:visible').first().click();
        await page.waitForLoadState('networkidle');
        const record = page.locator('[data-host-record]').filter({ has: page.locator('[data-host-removal-note]') }).first();
        await expect(record).toContainText('Deployed, snapshot removal unknown');
        await expect(record.locator('[data-snapshot-result]')).toHaveAttribute('data-snapshot-result', 'remove_unknown');
        await expect(record.getByRole('button', { name: 'Unblock' })).toHaveCount(0);
        expect(await overflow(page)).toBeLessThanOrEqual(0);
        await record.screenshot({ path: info.outputPath('stuck.png') });
        await page.goto(`${base}/attention`);
        await expect(page.locator('main')).toContainText('Snapshot removal of web unknown');
        expect(await overflow(page)).toBeLessThanOrEqual(0);
      });

      test('a restore from the list is reviewed and needs the name', async ({ page }, info) => {
        await open(page, 'library');
        const more = page.locator('.stack-more-tabs > summary'); if (await more.isVisible()) await more.click();
        await page.locator('[data-more-tab="History"]:visible, [role="tab"]#tab-History:visible').first().click();
        // Opening the tab reads the list again, which replaces it.
        await page.waitForLoadState('networkidle');
        const list = page.locator('[data-snapshot-list]');
        await expect(list.locator('[data-snapshot]')).toHaveCount(4);
        // A name beside the short ID, as deployed or else as the host has it, and
        // the ID alone where neither does.
        const deployed = list.locator('[data-snapshot]').first();
        await expect(deployed.locator('[data-snapshot-image]')).toHaveText('registry.example.com/synthetic/dashboard:stable');
        await expect(deployed.locator('[data-snapshot-image-id]')).toHaveText('aaaaaaaaaaaa');
        await expect(list.locator(`[data-snapshot="${'6'.repeat(32)}"] [data-snapshot-image]`)).toHaveText('registry.example.com/synthetic/web:0.9');
        const stuck = list.locator('[data-snapshot]').last();
        await expect(stuck.locator('[data-snapshot-image]')).toHaveCount(0);
        await expect(stuck.locator('[data-snapshot-image-id]')).toHaveText('cccccccccccc');
        await expect(stuck.locator('[data-snapshot-state]')).toHaveText('remove_unknown');
        await expect(stuck.locator('[data-snapshot-removal]')).toContainText('can no longer be restored');
        await expect(stuck.locator('[data-snapshot-restore]')).toHaveCount(0);
        await expect(stuck.locator('[data-snapshot-says]')).toHaveText('Removal unknown');
        // One line each: the rest is opened, by keyboard too.
        await expect(stuck.locator('[data-snapshot-state]')).toBeHidden();
        await stuck.locator('[aria-controls]').focus();
        await page.keyboard.press('Enter');
        await expect(stuck.locator('[data-snapshot-state]')).toBeVisible();
        await expect(stuck.locator('[data-snapshot-removal]')).toBeVisible();
        await expect(list.locator('[data-snapshot-foreign]')).toHaveText(['No record in Brine of who saved it. Restoring it takes its own confirmation.']);
        await expect(list).toContainText('Safety copy');
        await expect(list).toContainText('still stored');
        expect(await overflow(page)).toBeLessThanOrEqual(0);
        await list.screenshot({ path: info.outputPath('saved.png') });
        const restore = list.locator('[data-snapshot-restore]').first();
        await expect(restore).toBeVisible();
        await restore.focus();
        await page.keyboard.press('Enter');
        const review = page.locator('[data-host-review]');
        await expect(review.locator('[data-snapshot-step="restore"]')).toContainText('Everything written after that time is lost');
        await expect(review.locator('[data-snapshot-step="save"]')).toContainText('Safety copy of web');
        await expect(review.locator('input[name="confirm"]')).toBeVisible();
        await expect(review.locator('[data-host-redeploys]')).toContainText('This deploys the whole stack from the');
        await expect(review.locator('[data-host-apply-button]')).toContainText('Restore data on');
        expect(await overflow(page)).toBeLessThanOrEqual(0);
        await review.screenshot({ path: info.outputPath('restore.png') });
      });

      test('a snapshot Brine has no record of takes its own confirmation', async ({ page }, info) => {
        await open(page, 'library');
        const more = page.locator('.stack-more-tabs > summary'); if (await more.isVisible()) await more.click();
        await page.locator('[data-more-tab="History"]:visible, [role="tab"]#tab-History:visible').first().click();
        await page.waitForLoadState('networkidle');
        await page.locator('[data-snapshot-list] [data-snapshot]').filter({ hasText: 'No record in Brine' }).locator('[data-snapshot-restore]').click();
        const review = page.locator('[data-host-review]');
        const confirm = review.locator('[data-host-unrecorded="web"]');
        await expect(confirm).toContainText('2026-03-04 05:06 UTC');
        await expect(confirm).toContainText('with no record in Brine of who saved it');
        await expect(confirm.getByRole('checkbox')).not.toBeChecked();
        expect(await overflow(page)).toBeLessThanOrEqual(0);
        await review.locator('[data-host-apply]').screenshot({ path: info.outputPath('unrecorded.png') });
      });

      test('a review over unknown data offers the ways on in place', async ({ page }, info) => {
        await open(page, 'reports');
        await page.locator('[data-data-unknown="web"]').getByRole('button', { name: 'Keep data' }).click();
        const review = page.locator('[data-host-review]');
        await expect(review.locator('[data-host-accept-data]')).toContainText('will run on whatever is there now');
        expect(await overflow(page)).toBeLessThanOrEqual(0);
        await review.screenshot({ path: info.outputPath('accept.png') });
      });

      test('deleted data can start fresh, explained on its own', async ({ page }, info) => {
        await open(page, 'reports');
        const banner = page.locator('[data-data-unknown="web"]');
        await expect(banner.locator('[data-unknown-fresh-help]')).toContainText('only if you deleted the old data');
        await banner.getByRole('button', { name: 'start fresh' }).click();
        const review = page.locator('[data-host-review]');
        await expect(review.locator('[data-host-start-fresh]')).toContainText('Nothing is saved first');
        await expect(review.locator('[data-host-accept-data]')).toHaveCount(0);
        await expect(review.getByRole('button', { name: 'Start fresh on' })).toBeVisible();
        expect(await overflow(page)).toBeLessThanOrEqual(0);
        await review.screenshot({ path: info.outputPath('fresh.png') });
      });

      test('unknown data offers its ways on', async ({ page }, info) => {
        await open(page, 'reports');
        const banner = page.locator('[data-data-unknown="web"]');
        await expect(banner).toContainText('web is down: its data is unknown');
        await expect(banner.getByRole('button')).toHaveText([/Retry the restore/, /Keep data/, /Start fresh/]);
        // The fixture's safety copy is expired and its image is gone.
        await expect(banner.locator('[data-unknown-image-gone]')).toContainText('image of the safety copy');
        expect(await overflow(page)).toBeLessThanOrEqual(0);
        await banner.screenshot({ path: info.outputPath('unknown.png') });
        await page.goto(`${base}/attention`);
        await expect(page.locator('main')).toContainText('data is unknown');
        expect(await overflow(page)).toBeLessThanOrEqual(0);
      });
    });
  }
}
