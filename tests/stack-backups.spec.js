const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

// The fixture's host starts nothing.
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

// orchard saves its data and has a scheduled job, lantern's job is chosen,
// quarry's chosen job is gone, meadow's is paused and notes has nothing.
for (const theme of ['dark', 'light']) {
  for (const width of [1280, 390]) {
    test(`what backs a stack up, and which job: ${theme} ${width}`, async ({ page }, testInfo) => {
      await page.emulateMedia({ colorScheme: theme });
      await page.setViewportSize({ width, height: 900 });
      const panel = page.locator('[data-stack-backups]');
      const choice = panel.locator('#backup-chosen');
      const none = panel.locator('[data-backup-schedule]');
      const open = async stack => {
        await page.goto(root + `${stackPath(stack)}?tab=backups`);
        await expect(panel.locator('[data-backup-restoring]')).toBeVisible();
      };
      const shot = async name => {
        expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
        await page.screenshot({ path: testInfo.outputPath(`backup-${name}-${theme}-${width}.png`), fullPage: true });
      };

      await open('orchard');
      await expect(panel.locator('[data-backup-lines]')).toContainText('Next');
      await expect(choice.locator('option')).toHaveText(['None', 'backup: daily 04:10']);
      await expect(choice).toHaveValue('');
      await expect(none).toHaveCount(0);
      await expect(panel.locator('[data-backup-now]')).toBeEnabled();
      await shot('save');

      await open('lantern');
      await expect(panel.locator('[data-backup-line="backup"]')).toContainText('Succeeded');
      await expect(choice).toHaveValue('backup');
      await expect(none).toHaveCount(0);
      await shot('job');

      await open('quarry');
      await expect(panel.locator('[data-backup-job-state]')).toHaveText('Job gone');
      await expect(choice).toHaveValue('dump');
      await expect(none).toHaveText('No backup');
      await expect(panel.locator('[data-backup-now]')).toHaveCount(0);
      await shot('gone');

      await open('meadow');
      await expect(panel.locator('[data-backup-lines]')).toContainText('Paused');
      await expect(panel.locator('[data-backup-lines] [data-jobs-link]')).toHaveAttribute('href', /\?tab=jobs$/);
      await expect(none).toHaveText('No backup');
      await shot('paused');

      await open('notes');
      await expect(none).toHaveText('No backup');
      const nothing = panel.locator('[data-backup-nothing]');
      await expect(nothing).toContainText('No scheduled job or save deployed');
      await expect(nothing.locator('a').first()).toHaveAttribute('href', /\/backups\/daily\/#write-the-job$/);
      await expect(nothing.locator('a').last()).toHaveAttribute('href', /\/backups\/data\/#add-it-to-a-service$/);
      await expect(choice).toHaveCount(0);
      await expect(panel.locator('[data-backup-now]')).toHaveCount(0);
      await shot('none');
    });
  }
}

test('the backup job is chosen and run by keyboard', async ({ page }) => {
  await page.goto(root + `${stackPath('orchard')}?tab=backups`);
  const panel = page.locator('[data-stack-backups]');
  const choice = panel.locator('#backup-chosen'), save = panel.locator('#backup-choose');
  await choice.focus();
  await page.keyboard.type('backup');
  await expect(choice).toHaveValue('backup');
  await save.press('Enter');
  await expect(panel.getByText('Saved.', { exact: true })).toBeVisible();
  await expect(save).toBeFocused();
  await expect(panel.locator('[data-backup-line]')).toHaveCount(2);
  await page.reload();
  await expect(choice).toHaveValue('backup');
  // The fixture's host starts nothing, which the tab says.
  await panel.locator('[data-backup-now]').press('Enter');
  await expect(panel.getByRole('alert')).toContainText('Nothing was started.');
  await choice.selectOption('');
  await save.press('Enter');
  await expect(panel.locator('[data-backup-line]')).toHaveCount(1);
});

test('how to get data back opens by keyboard, by what backs the stack up', async ({ page }) => {
  const panel = page.locator('[data-stack-backups]');
  const restoring = panel.getByRole('button', { name: 'Restoring' });
  await page.goto(root + `${stackPath('orchard')}?tab=backups`);
  await restoring.press('Enter');
  await expect(panel.locator('[data-backup-restoring] a[href$="?tab=history"]')).toBeVisible();
  await page.goto(root + `${stackPath('lantern')}?tab=backups`);
  await restoring.press('Enter');
  await expect(panel.getByRole('link', { name: 'Restore guide' })).toHaveAttribute('href', /\/backups\/daily\/#get-the-data-back$/);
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
// attention has one row for both, until the warning is turned off.
for (const [theme, width] of [['dark', 1280], ['light', 390]]) {
  test(`stacks with no backup are one row, until turned off, by keyboard: ${theme} ${width}`, async ({ page }, testInfo) => {
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    await page.emulateMedia({ colorScheme: theme });
    await page.setViewportSize({ width, height: 900 });
    const row = page.locator('#attention-queue [data-stacks]');
    const names = row.locator('li a');
    const fits = async () => expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
    const attention = async () => { await page.goto(root + '/attention'); await expect(page.locator('#attention-queue')).toBeVisible(); };

    await attention();
    await expect(row).toContainText('2 stacks');
    await expect(row).toContainText('No backup');
    await expect(names.first()).toBeHidden();
    await row.locator('[aria-expanded]').first().press('Enter');
    await expect(names).toHaveText(['media', 'observability']);
    await fits();
    await page.screenshot({ path: testInfo.outputPath(`no-backup-${theme}-${width}.png`), fullPage: true });

    await names.first().press('Enter');
    await expect(page).toHaveURL(root + `${stackPath('media')}?tab=backups`);
    await expect(page.locator('[data-stack-backups] [data-backup-schedule]')).toHaveText('No backup');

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
    await attention();
    await expect(row).toContainText('2 stacks');
    expect(errors).toEqual([]);
  });
}

// The fixture's host starts nothing, so a run that waits is played: the tab is
// given what reads it again until the run ended.
test('a backup is followed while the tab is shown', async ({ page }) => {
  let waiting = true, reads = 0;
  await page.route(/\/web\/stacks\/.*\/backups$/, async route => {
    reads++;
    const response = await route.fetch();
    let body = await response.text();
    const url = new URL(route.request().url()).pathname;
    if (waiting) {
      body = body.replace('data-backup-last>', `data-backup-last><span class="sr-only" data-backup-following hx-get="${url}" hx-trigger="every 3s" hx-target="closest [data-backup-last]" hx-select="[data-backup-last]" hx-swap="outerHTML" data-poll-seen></span>`);
    }
    await route.fulfill({ response, body });
  });
  await page.clock.install();
  await page.goto(root + `${stackPath('lantern')}?tab=backups`);
  const panel = page.locator('[data-stack-backups]');
  const following = panel.locator('[data-backup-following]');
  await expect(following).toHaveCount(1);
  await page.clock.runFor(3500);
  await expect.poll(() => reads).toBe(2);
  await page.locator('#tab-Overview').click();
  await page.clock.runFor(10000);
  expect(reads).toBe(2);
  waiting = false;
  await page.locator('#tab-Backups').click();
  await page.clock.runFor(3500);
  await expect(following).toHaveCount(0);
  await expect(panel.locator('[data-backup-last]')).toHaveCount(1);
  await expect(panel.locator('[data-backup-job-state], #backup-chosen')).toHaveCount(1);
  expect(reads).toBe(3);
});

test('switches of their own forms stand as close as the rows of one form', async ({ page }) => {
  const pitch = async (path, rows) => {
    await page.goto(root + path);
    const tops = await page.locator(rows).evaluateAll(all => all.map(box => box.getBoundingClientRect().top));
    return Math.round(tops[1] - tops[0]);
  };
  const agents = await pitch('/settings/agents', 'input.ui-switch[name="tool"]');
  expect(await pitch('/settings/alerts', '#needs-attention input.ui-switch')).toBe(agents);
});

test('at 320 px the tabs of a stack scroll in one line, with the chosen one in view', async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 640 });
  await page.goto(root + `${stackPath('orchard')}?tab=jobs`);
  const list = page.getByRole('tablist', { name: 'Stack sections' });
  await expect(page.locator('#tab-Jobs')).toHaveAttribute('aria-selected', 'true');
  const tops = await list.locator('[role="tab"]:visible').evaluateAll(all => all.map(tab => tab.getBoundingClientRect().top));
  expect(new Set(tops).size).toBe(1);
  const inView = id => list.evaluate((box, id) => {
    const outer = box.getBoundingClientRect(), own = document.getElementById(id).getBoundingClientRect();
    return own.left >= outer.left - 1 && own.right <= outer.right + 1;
  }, id);
  await expect.poll(() => inView('tab-Jobs')).toBe(true);
  await page.locator('#tab-Jobs').press('Home');
  await expect.poll(() => inView('tab-Overview')).toBe(true);
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(320);
});

test('the heading Hidden stands clear of the queue above it', async ({ page }) => {
  await page.goto(root + '/attention');
  const row = page.locator('#attention-queue [data-stacks]');
  await row.locator('[aria-expanded]').first().click();
  await row.locator('li [data-hide]').first().click();
  await page.locator('[data-hide-for="keep"]:visible').click();
  const heading = page.locator('#hidden-heading');
  await expect(heading).toBeVisible();
  const gap = await heading.evaluate(h => h.getBoundingClientRect().top - document.querySelector('[aria-label="Needs attention"]').getBoundingClientRect().bottom);
  expect(gap).toBeGreaterThanOrEqual(32);
  await page.locator('.hidden-list [data-show]').click();
  await expect(heading).toHaveCount(0);
});
