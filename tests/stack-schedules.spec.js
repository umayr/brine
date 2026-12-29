const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

// The fixture saves a schedule and queues a run; nothing runs it.
const root = process.env.BRINE_STACK_BACKUPS_BASE_URL;
test.skip(!root, 'Requires the disposable authenticated webhook fixture');

// Both runs use the same job of the same stack.
test.describe.configure({ mode: 'serial' });

for (const [theme, label, size] of [['dark', 'desktop', { width: 1440, height: 900 }], ['light', 'mobile', { width: 390, height: 850 }]]) {
  test(`a job is scheduled, run, turned off and removed by keyboard: ${theme} ${label}`, async ({ page }, testInfo) => {
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    await page.emulateMedia({ colorScheme: theme });
    await page.setViewportSize(size);
    await page.goto(root + '/login');
    await page.getByLabel('Username').fill('admin');
    await page.getByLabel('Password').fill('fixture-only-not-a-secret');
    await page.getByRole('button', { name: /sign in|log in/i }).press('Enter');
    await expect(page).toHaveURL(root + '/');
    await page.goto(root + `${stackPath('homepage')}?tab=backups`);
    const panel = page.locator('[data-job-schedules]');
    await panel.scrollIntoViewIfNeeded();
    const row = panel.locator('[data-job-schedule="migrate"]');
    const fits = async () => expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(size.width);
    await expect(panel.locator('[data-schedules-none]')).toBeVisible();

    await panel.locator('[data-schedule-add]').press('Enter');
    const form = panel.locator('[data-schedule-form]');
    await expect(form.locator('#schedule-job')).toBeFocused();
    await form.locator('#schedule-job').selectOption('migrate');
    await form.locator('#schedule-when').selectOption('180');
    await form.locator('#schedule-at').fill('00:50');
    await form.locator('#schedule-zone').fill('Nowhere/Town');
    await form.locator('#schedule-zone').press('Enter');
    await expect(panel.getByRole('alert')).toContainText('Nothing was saved.');
    // A refused save keeps what was typed.
    await expect(form.locator('#schedule-when')).toHaveValue('180');
    await form.locator('#schedule-zone').fill('Europe/London');
    await form.locator('#schedule-zone').press('Enter');
    await expect(panel).toContainText('Schedule saved.');
    await expect(row).toContainText('Every 3 hours from 00:50 (Europe/London)');
    await expect(row.locator('[data-schedule-last]')).toHaveText('No run yet');
    await fits();

    await row.locator('[data-schedule-edit]').press('Enter');
    await expect(form.locator('#schedule-when')).toBeFocused();
    await form.locator('#schedule-when').selectOption('30');
    await form.locator('#schedule-at').press('Enter');
    await expect(row).toContainText('Every 30 minutes from 00:50');

    await row.locator('[data-schedule-run]').press('Enter');
    await expect(panel).toContainText('Run queued.');
    await expect(row.locator('[data-schedule-last]')).toContainText('Queued');
    await expect(row.locator('[data-schedule-last] time')).toHaveText(/just now|ago/);
    await expect(row.locator('[data-schedule-run]')).toBeFocused();
    await page.keyboard.press('Enter');
    await expect(panel.getByRole('alert')).toContainText('Nothing was started.');
    await panel.locator('#schedules-refresh').press('Enter');
    await expect(panel.getByRole('alert')).toHaveCount(0);
    await fits();
    await page.screenshot({ path: testInfo.outputPath(`schedules-${theme}-${label}.png`), fullPage: true });

    await row.locator('[data-schedule-enable]').press('Enter');
    await expect(row.locator('[data-schedule-last]')).toContainText('Turned off');
    await expect(row.locator('[data-schedule-run]')).toBeDisabled();
    await expect(row.locator('[data-schedule-enable]')).toBeFocused();

    await page.goto(root + '/settings/webhooks#incoming');
    const listed = page.getByRole('article', { name: 'Job migrate of homepage' });
    await expect(listed).toContainText('Every 30 minutes from 00:50');
    await expect(listed.getByRole('button', { name: 'Edit' })).toHaveCount(0);
    await listed.getByRole('link', { name: 'Schedules' }).press('Enter');
    await expect(page).toHaveURL(root + `${stackPath('homepage')}?tab=backups`);

    await panel.scrollIntoViewIfNeeded();
    await row.locator('[data-schedule-remove]').press('Enter');
    await page.locator('#confirm-modal').getByRole('button', { name: 'Remove schedule' }).press('Enter');
    await expect(panel).toContainText('Schedule removed.');
    await expect(panel.locator('[data-schedules-none]')).toBeVisible();
    await fits();
    expect(errors).toEqual([]);
  });
}
