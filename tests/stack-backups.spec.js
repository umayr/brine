const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

// The fixture saves and queues a backup; nothing runs it.
const root = process.env.BRINE_STACK_BACKUPS_BASE_URL;
test.skip(!root, 'Requires the disposable authenticated webhook fixture');

let state;
test.beforeAll(async ({ browser }) => {
  if (!root) return;
  const context = await browser.newContext();
  const page = await context.newPage();
  await page.goto(root + '/login');
  await page.getByLabel('Username').fill('admin');
  await page.getByLabel('Password').fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: /sign in|log in/i }).click();
  await expect(page).toHaveURL(root + '/');
  state = await context.storageState();
  await context.close();
});
test.beforeEach(async ({ context }) => { if (state) await context.addCookies(state.cookies); });

// The job is one the stack's file has. The fixture's stacks have several, one
// and none, and one has a backup of a job that is gone. Of those with a snapshot
// block, gallery and vault were deployed with it, mailbox never was, and the
// last deploy of ferry failed.
for (const theme of ['dark', 'light']) {
  for (const width of [1280, 390]) {
    test(`the form offers the stack's own jobs: ${theme} ${width}`, async ({ page }, testInfo) => {
      await page.emulateMedia({ colorScheme: theme });
      await page.setViewportSize({ width, height: 900 });
      const panel = page.locator('[data-stack-backups]');
      const job = panel.locator('#backup-job');
      const open = async stack => {
        await page.goto(root + `${stackPath(stack)}?tab=backups`);
        await expect(panel.locator('[data-backup-restoring]')).toBeVisible();
      };
      const shot = async name => {
        expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
        await page.screenshot({ path: testInfo.outputPath(`jobs-${name}-${theme}-${width}.png`), fullPage: true });
      };

      await open('observability');
      await expect(job).toHaveValue('backup');
      await expect(job.locator('option')).toHaveText(['backup']);
      await shot('one');

      await open('homepage');
      await expect(job.locator('option')).toHaveText(['Choose a job', 'backup', 'migrate']);
      await expect(job).toHaveValue('');
      await shot('several');

      await open('notes');
      const nothing = panel.locator('[data-backup-nothing]');
      await expect(nothing).toContainText('No backup job or snapshot block');
      await expect(nothing.locator('a').first()).toHaveAttribute('href', /\/backups\/daily\/#write-the-job$/);
      await expect(nothing.locator('a').last()).toHaveAttribute('href', /\/backups\/data\/#add-it-to-a-service$/);
      await expect(job).toHaveCount(0);
      await shot('none');

      await open('ledger');
      await expect(panel.locator('[data-backup-job-gone]')).toContainText('The stack has no job "dump".');
      await expect(panel.locator('[data-backup-now]')).toBeDisabled();
      await expect(panel.locator('[data-backup-schedule]')).toContainText('dump');
      await expect(job).toHaveValue('');
      await shot('gone');
    });
  }
}

// Last for the stack with the gone job, which it repairs.
test('a job that is gone is replaced by one the stack has, by keyboard', async ({ page }) => {
  await page.goto(root + `${stackPath('ledger')}?tab=backups`);
  const panel = page.locator('[data-stack-backups]');
  const save = panel.getByRole('button', { name: 'Save schedule' });
  // Nothing is saved until a job is chosen.
  await save.press('Enter');
  await expect(panel.locator('#backup-job:invalid')).toBeFocused();
  await panel.locator('#backup-job').selectOption('export');
  await save.press('Enter');
  await expect(panel.getByText('Schedule saved.')).toBeVisible();
  await expect(panel.locator('[data-backup-job-gone]')).toHaveCount(0);
  await expect(panel.locator('[data-backup-now]')).toBeEnabled();
});

for (const [theme, label, size] of [['dark', 'desktop', { width: 1440, height: 900 }], ['light', 'mobile', { width: 390, height: 850 }]]) {
  test(`a stack's backup is scheduled, asked for and removed: ${theme} ${label}`, async ({ page }, testInfo) => {
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    await page.emulateMedia({ colorScheme: theme });
    await page.setViewportSize(size);
    await page.goto(root + stackPath('homepage'));
    const more = page.locator('.stack-more-tabs > summary'); if (await more.isVisible()) await more.click();
    await page.locator('[data-more-tab="Backups"]:visible, [role="tab"]#tab-Backups:visible').first().click();
    const panel = page.locator('[data-stack-backups]');
    const fits = async () => expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(size.width);
    // Before a backup there is nothing to warn of.
    await expect(panel).toContainText('No backup scheduled');
    // How to get data back opens in place, with the guide.
    await panel.getByRole('button', { name: 'Restoring' }).press('Enter');
    await expect(panel.getByRole('link', { name: 'Restore guide' })).toHaveAttribute('href', /\/backups\/daily\/#get-the-data-back$/);
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(size.width);
    await expect(panel.locator('.ui-alert')).toHaveCount(0);
    await expect(panel.locator('[data-backup-now]')).toHaveCount(0);
    await fits();

    await panel.locator('#backup-job').selectOption('backup');
    await panel.getByLabel('Time zone').fill('Nowhere/Town');
    await panel.getByRole('button', { name: 'Save schedule' }).click();
    await expect(panel.getByRole('alert')).toContainText('Nothing was saved.');

    await panel.getByLabel('Time zone').fill('Europe/London');
    await panel.getByRole('button', { name: 'Save schedule' }).click();
    await expect(panel).toContainText('Schedule saved.');
    await expect(panel.locator('[data-backup-schedule]')).toContainText('daily at 03:00 (Europe/London)');
    await expect(panel).toContainText('No run yet');

    await panel.locator('[data-backup-now]').click();
    await expect(panel.locator('[data-backup-last]')).toContainText('Queued');
    await expect(panel.locator('[data-backup-last] time')).toHaveText(/just now|ago/);
    await panel.locator('[data-backup-now]').click();
    await expect(panel.getByRole('alert')).toContainText('queued, running or unresolved');
    await expect(panel.locator('[data-backup-unproven]')).toHaveCount(0);
    await fits();
    await page.screenshot({ path: testInfo.outputPath(`backups-${theme}-${label}.png`), fullPage: true });

    await page.goto(root + '/settings/webhooks#incoming');
    const row = page.getByRole('article', { name: 'Backup of homepage' });
    await expect(row).toContainText('Daily');
    await expect(row.getByRole('button', { name: 'Edit' })).toHaveCount(0);
    await row.getByRole('link', { name: 'Backups' }).click();
    await expect(page).toHaveURL(root + `${stackPath('homepage')}?tab=backups`);

    await panel.getByRole('button', { name: 'Remove' }).click();
    await page.locator('#confirm-modal').getByRole('button', { name: 'Remove schedule' }).click();
    await expect(panel).toContainText('Schedule removed.');
    await expect(panel).toContainText('No backup scheduled');
    expect(errors).toEqual([]);
  });
}

for (const theme of ['dark', 'light']) {
  for (const width of [1280, 390]) {
    test(`what is backed up is offered by what is deployed: ${theme} ${width}`, async ({ page }, testInfo) => {
      await page.emulateMedia({ colorScheme: theme });
      await page.setViewportSize({ width, height: 900 });
      const panel = page.locator('[data-stack-backups]');
      const data = panel.locator('#backup-of-data'), job = panel.locator('#backup-of-job'), note = panel.locator('[data-backup-data-note]');
      const open = async stack => {
        await page.goto(root + `${stackPath(stack)}?tab=backups`);
        await expect(panel.locator('[data-backup-restoring]')).toBeVisible();
      };
      const shot = async name => {
        expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
        await page.screenshot({ path: testInfo.outputPath(`what-${name}-${theme}-${width}.png`), fullPage: true });
      };

      await open('gallery');
      await expect(data).toBeChecked();
      await expect(job).not.toBeChecked();
      await expect(panel.locator('[data-backup-stops]')).toHaveText('services stop while saved');
      await expect(panel.locator('[data-backup-job-row]')).toBeHidden();
      await expect(panel.locator('#backup-job')).toBeDisabled();
      await shot('both');
      await job.check();
      await expect(panel.locator('#backup-job')).toBeVisible();
      await expect(panel.locator('#backup-job')).toBeEnabled();
      await shot('a-job');
      await panel.getByRole('button', { name: 'Restoring' }).click();
      await expect(panel.locator('[data-backup-restoring] a[href$="?tab=history"]')).toBeVisible();
      await shot('restoring');

      await open('mailbox');
      await expect(note).toHaveText('Stack data: deploy the stack first.');
      await expect(data).toHaveCount(0);
      await expect(panel.locator('[data-backup-nothing]')).toHaveCount(0);
      await shot('not-deployed');

      await open('ferry');
      await expect(note).toHaveText('Stack data: not known, the last deploy did not succeed.');
      await expect(data).toHaveCount(0);
      await expect(panel.locator('[data-backup-nothing]')).toHaveCount(0);
      await shot('not-known');
    });
  }
}

test('stack data is scheduled weekly by keyboard, and the limit follows the day until it is set', async ({ page }, testInfo) => {
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  await page.goto(root + `${stackPath('vault')}?tab=backups`);
  const panel = page.locator('[data-stack-backups]');
  const day = panel.locator('#backup-day'), age = panel.locator('#backup-age'), row = panel.locator('[data-backup-schedule]');
  await expect(panel.locator('#backup-of-data')).toBeChecked();
  await expect(panel.locator('#backup-job')).toHaveCount(0);
  await expect(age).toHaveValue('36');
  await day.focus();
  await page.keyboard.type('Monday');
  await expect(day).toHaveValue('mon');
  await expect(age).toHaveValue('180');
  await panel.getByLabel('Time zone').fill('Europe/London');
  const save = panel.getByRole('button', { name: 'Save schedule' });
  await save.press('Enter');
  await expect(panel.getByText('Schedule saved.')).toBeVisible();
  await expect(save).toBeFocused();
  await expect(row).toContainText('Stack data weekly on Monday at 03:00 (Europe/London)');
  await expect(day).toHaveValue('mon');
  await expect(age).toHaveValue('180');
  // A saved preset still follows; one the owner typed does not.
  await day.selectOption('');
  await expect(age).toHaveValue('36');
  await age.fill('50');
  await day.selectOption('fri');
  await expect(age).toHaveValue('50');
  await panel.getByRole('button', { name: 'Restoring' }).press('Enter');
  await expect(panel.locator('[data-backup-restoring] a[href$="?tab=history"]')).toBeVisible();
  await page.reload();
  await panel.locator('[data-backup-now]').click();
  await expect(panel.locator('[data-backup-last]')).toContainText('Queued');
  for (const theme of ['dark', 'light']) {
    for (const width of [1280, 390]) {
      await page.emulateMedia({ colorScheme: theme });
      await page.setViewportSize({ width, height: 900 });
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
      await page.screenshot({ path: testInfo.outputPath(`data-weekly-${theme}-${width}.png`), fullPage: true });
    }
  }

  await page.goto(root + '/settings/webhooks#incoming');
  await expect(page.getByRole('article', { name: 'Backup of vault' })).toContainText('Weekly Monday 03:00 · Europe/London');
  await page.goto(root + `${stackPath('vault')}?tab=backups`);
  await panel.getByRole('button', { name: 'Remove' }).click();
  await page.locator('#confirm-modal').getByRole('button', { name: 'Remove schedule' }).click();
  await expect(panel).toContainText('No backup scheduled');
  expect(errors).toEqual([]);
});

test('a job and the stack data are chosen by keyboard, and a job schedule stays one', async ({ page }) => {
  await page.goto(root + `${stackPath('gallery')}?tab=backups`);
  const panel = page.locator('[data-stack-backups]');
  const data = panel.locator('#backup-of-data'), job = panel.locator('#backup-of-job'), row = panel.locator('[data-backup-schedule]');
  const save = panel.getByRole('button', { name: 'Save schedule' });
  await data.focus();
  await page.keyboard.press('ArrowDown');
  await expect(job).toBeChecked();
  await expect(panel.locator('#backup-job')).toBeEnabled();
  await save.press('Enter');
  await expect(panel.getByText('Schedule saved.')).toBeVisible();
  await expect(row).toContainText('backup daily at 03:00');

  await page.reload();
  await expect(job).toBeChecked();
  await expect(data).not.toBeChecked();
  await expect(panel.locator('#backup-job')).toHaveValue('backup');
  await expect(row).toContainText('backup daily at 03:00');
  await expect(panel.locator('#backup-age')).toHaveValue('36');

  await job.focus();
  await page.keyboard.press('ArrowUp');
  await expect(data).toBeChecked();
  await expect(panel.locator('[data-backup-job-row]')).toBeHidden();
  await save.press('Enter');
  await expect(row).toContainText('Stack data daily at 03:00');
  await panel.getByRole('button', { name: 'Remove' }).click();
  await page.locator('#confirm-modal').getByRole('button', { name: 'Remove schedule' }).click();
  await expect(panel).toContainText('No backup scheduled');
});

// The answer replaces the panel, button and all.
test('saving the schedule and backing up keep the keyboard where it was', async ({ page }) => {
  await page.goto(root + `${stackPath('homepage')}?tab=backups`);
  const panel = page.locator('[data-stack-backups]');
  await panel.locator('#backup-job').selectOption('backup');
  await panel.locator('#backup-at').fill('03:00');
  const save = panel.getByRole('button', { name: 'Save schedule' });
  await save.press('Enter');
  await expect(panel.getByText('Schedule saved.')).toBeVisible();
  await expect(save).toBeFocused();
  await panel.getByRole('button', { name: 'Refresh' }).press('Enter');
  await expect(panel.getByRole('button', { name: 'Refresh' })).toBeFocused();
});

for (const [theme, label, size] of [['dark', 'desktop', { width: 1440, height: 900 }], ['light', 'mobile', { width: 390, height: 850 }]]) {
  test(`a destination is saved in Settings and chosen on a stack: ${theme} ${label}`, async ({ page }, testInfo) => {
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    await page.emulateMedia({ colorScheme: theme });
    await page.setViewportSize(size);
    const fits = async () => expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(size.width);
    const name = 'nas-' + label;
    await page.goto(root + '/settings/backup');
    const form = page.locator('#dest-title ~ form');
    await form.getByLabel('Name').fill(name);
    await form.getByLabel('Address').fill('rest:http://app:hunter2@nas:8000/app');
    await form.getByRole('button', { name: 'Save destination' }).click();
    await expect(form.getByRole('status')).toContainText('must hold no password');
    await expect(form.getByRole('status')).not.toContainText('hunter2');
    await form.getByLabel('Address').fill('rest:http://nas:8000/app');
    await form.getByRole('button', { name: 'Environment variables for restic' }).press('Enter');
    await form.getByRole('textbox', { name: 'Variable' }).first().fill('AWS_SECRET_ACCESS_KEY');
    await form.getByRole('button', { name: 'Save destination' }).press('Enter');
    const saved = page.locator(`[data-destination="${name}"]`);
    await expect(saved).toContainText('backup-aws-secret-access-key');
    await expect(saved.locator('[data-destination-uses]')).toHaveText('');
    await fits();
    await saved.getByLabel('Change ' + name).press('Enter');
    await fits();
    await page.screenshot({ path: testInfo.outputPath(`destinations-${theme}-${label}.png`), fullPage: true });

    await page.goto(root + `${stackPath('homepage')}?tab=backups`);
    const panel = page.locator('[data-backup-destination]');
    await panel.getByText(`What ${name} sets`).press('Enter');
    await expect(panel.locator(`[data-destination-sets="${name}"]`)).toContainText('BACKUP_ADDRESS = rest:http://nas:8000/app');
    await panel.getByLabel('Destination').selectOption(name);
    await panel.getByRole('button', { name: 'Choose' }).press('Enter');
    await expect(page.locator('[data-stack-backups]')).toContainText('Press Plan to see what they change.');
    await expect(panel.getByLabel('Destination').locator('option:checked')).toContainText(name);
    await fits();
    await page.screenshot({ path: testInfo.outputPath(`destination-chosen-${theme}-${label}.png`), fullPage: true });

    await page.goto(root + '/settings/backup');
    await expect(saved.locator('[data-destination-uses]')).toContainText('homepage');
    await saved.getByRole('button', { name: `Remove ${name}` }).click();
    await page.locator('#confirm-modal').getByRole('button', { name: 'Remove destination' }).click();
    await expect(saved).toHaveCount(0);

    await page.goto(root + `${stackPath('homepage')}?tab=backups`);
    await expect(panel.locator('[data-destination-differs]')).toContainText('no longer in Settings');
    await panel.getByLabel('Destination').selectOption('');
    await panel.getByRole('button', { name: 'Choose' }).click();
    await expect(panel).toContainText('No destinations');
    await expect(panel.locator('[data-destination-differs]')).toHaveCount(0);
    expect(errors).toEqual([]);
  });
}

// media and observability write to storage and have no schedule, so Needs
// attention has one row for both, and an ordinary row once only one is left.
for (const [theme, width] of [['dark', 1280], ['light', 390]]) {
  test(`stacks with no backup are one row, until not needed or turned off, by keyboard: ${theme} ${width}`, async ({ page }, testInfo) => {
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    await page.emulateMedia({ colorScheme: theme });
    await page.setViewportSize({ width, height: 900 });
    const row = page.locator('#attention-queue [data-stacks]');
    const names = row.locator('li a');
    const one = page.locator('#attention-queue [data-row]').filter({ hasText: 'No backup' });
    const fits = async () => expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
    const attention = async () => { await page.goto(root + '/attention'); await expect(page.locator('#attention-queue')).toBeVisible(); };

    await attention();
    await expect(row).toContainText('2 stacks');
    await expect(row).toContainText('No backup');
    await expect(names.first()).toBeHidden();
    await row.locator('[aria-expanded]').press('Enter');
    await expect(names).toHaveText(['media', 'observability']);
    await fits();
    await page.screenshot({ path: testInfo.outputPath(`no-backup-${theme}-${width}.png`), fullPage: true });

    await names.first().press('Enter');
    await expect(page).toHaveURL(root + `${stackPath('media')}?tab=backups`);
    const panel = page.locator('[data-stack-backups]');
    const need = panel.locator('[data-backup-need]');
    await need.press('Enter');
    await expect(panel.locator('[data-backup-schedule]')).toHaveText('Backup not needed');
    await expect(need).toBeFocused();
    await fits();
    await attention();
    await expect(row).toHaveCount(0);
    await expect(one).toContainText('observability');

    const box = page.locator('#switch-warn-no-backup');
    const turn = async on => {
      await page.goto(root + '/settings/alerts');
      await expect(box).toBeChecked({ checked: !on });
      await box.press('Space');
      await page.locator('form.set-switch').filter({ has: box }).locator('button[type="submit"]').press('Enter');
      await expect(page).toHaveURL(/saved=warn-no-backup/);
      await expect(box).toBeChecked({ checked: on });
      await fits();
    };
    await turn(false);
    await page.screenshot({ path: testInfo.outputPath(`warnings-${theme}-${width}.png`), fullPage: true });
    await attention();
    await expect(page.locator('#attention-queue')).not.toContainText('No backup');
    await turn(true);

    await page.goto(root + `${stackPath('media')}?tab=backups`);
    await need.press('Enter');
    await expect(panel.locator('[data-backup-schedule]')).toHaveText('No backup scheduled');
    await attention();
    await expect(row).toContainText('2 stacks');
    expect(errors).toEqual([]);
  });
}
