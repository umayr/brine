const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

// The fixture keeps what is hidden in its own temporary folder. Its stacks have
// a failed deploy, containers that are down and no backup.
const root = process.env.BRINE_HIDDEN_BASE_URL;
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

// Each test leaves nothing hidden.
test.afterEach(async ({ page }) => {
  await page.goto(root + '/attention');
  const show = page.locator('#attention-queue [data-show]');
  while (await show.count()) {
    const before = await show.count();
    await show.first().click();
    await expect(show).toHaveCount(before - 1);
  }
});

const rows = page => page.locator('#attention-queue [role="list"][aria-label="Needs attention"] > [data-row]');
const row = (page, subject) => rows(page).filter({ has: page.locator('.ui-alert-text b', { hasText: subject }) });
const hidden = page => page.locator('#attention-queue [data-hidden]');

async function choose(page, button, choice) {
  await button.focus();
  await button.press('Enter');
  const menu = page.locator(`#${await button.getAttribute('aria-controls')}`);
  await expect(menu).toBeVisible();
  for (let i = 0; i < 5 && !await menu.locator(`[data-hide-for="${choice}"]:focus`).count(); i++) await page.keyboard.press('ArrowDown');
  await expect(menu.locator(`[data-hide-for="${choice}"]`)).toBeFocused();
  await page.keyboard.press('Enter');
}

const focused = page => page.evaluate(() => document.activeElement?.tagName);

for (const [theme, width] of [['dark', 1280], ['light', 1280], ['dark', 390], ['light', 390]]) {
  test(`a message is hidden, put off, undone and shown again, by keyboard: ${theme} ${width}`, async ({ page }, testInfo) => {
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    await page.emulateMedia({ colorScheme: theme });
    await page.setViewportSize({ width, height: 900 });
    const shot = async name => {
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
      await page.screenshot({ path: testInfo.outputPath(`${name}-${theme}-${width}.png`), fullPage: true });
    };

    await page.goto(root + '/attention');
    const crashed = row(page, 'sandbox');
    const button = crashed.locator('[data-hide]');
    await expect(button).toBeVisible();
    await shot('attention');

    await button.press('Enter');
    await expect(crashed.locator('.ui-menu-pop')).toBeInViewport({ ratio: 1 });
    await shot('menu');
    await page.keyboard.press('Escape');
    await expect(button).toBeFocused();

    await choose(page, button, 'tomorrow');
    const toast = page.locator('#toasts .ui-alert');
    await expect(toast).toContainText('Hidden until tomorrow 08:00');
    const undo = toast.getByRole('button', { name: 'Undo' });
    await expect(undo).toBeFocused();
    await expect(crashed).toHaveCount(0);
    await expect(hidden(page)).toContainText('tomorrow 08:00');
    await shot('put-off');
    await undo.press('Enter');
    await expect(crashed).toHaveCount(1);
    await expect(hidden(page)).toHaveCount(0);

    await choose(page, button, 'keep');
    await expect(crashed).toHaveCount(0);
    await expect(toast.getByRole('button', { name: 'Undo' })).toBeFocused();
    // Leaving Undo goes back into the page.
    await page.keyboard.press('Tab');
    expect(await focused(page)).not.toBe('BODY');

    await page.goto(root + '/');
    const count = page.locator('#alerts-hidden');
    await expect(count).toHaveText('1 hidden');
    await expect(page.getByRole('list', { name: 'What needs you' })).not.toContainText('sandbox db');
    await expect(page.locator('.page-headline, h1').first()).toContainText('1 needs you');
    await shot('dashboard');
    await count.press('Enter');
    await expect(page).toHaveURL(root + '/attention#hidden-heading');
    await expect(hidden(page)).toHaveCount(1);
    // The heading says that it is hidden.
    await expect(hidden(page).locator('small')).toHaveCount(0);
    await hidden(page).locator('[aria-expanded]').press('Enter');
    await expect(hidden(page)).toContainText('Hidden by the local owner');
    await shot('hidden');

    await page.goto(root + stackPath('sandbox'));
    const line = page.locator('#stack-hidden [data-hidden]');
    await expect(line).toContainText('db crashed');
    await expect(line.locator('small')).toHaveText('hidden');
    await shot('stack');
    await line.locator('[data-show]').press('Enter');
    await expect(line).toHaveCount(0);
    expect(await focused(page)).not.toBe('BODY');
    await page.goto(root + '/attention');
    await expect(crashed).toHaveCount(1);
    expect(errors).toEqual([]);
  });

  test(`one of the stacks with no backup is hidden, and on its Backups tab: ${theme} ${width}`, async ({ page }, testInfo) => {
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    await page.emulateMedia({ colorScheme: theme });
    await page.setViewportSize({ width, height: 900 });
    const shot = async name => {
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
      await page.screenshot({ path: testInfo.outputPath(`${name}-${theme}-${width}.png`), fullPage: true });
    };

    await page.goto(root + '/attention');
    const several = page.locator('#attention-queue [data-stacks]');
    await expect(several).toContainText('4 stacks');
    await several.locator('[aria-expanded]').first().press('Enter');
    const media = several.locator('li').filter({ has: page.locator('a', { hasText: 'media' }) });
    await shot('stacks');
    await choose(page, media.locator('[data-hide]'), 'week');
    await expect(several).toContainText('3 stacks');
    await expect(hidden(page)).toContainText('media');

    await page.goto(root + `${stackPath('media')}?tab=backups`);
    const panel = page.locator('[data-stack-backups]');
    const schedule = panel.locator('[data-backup-schedule]');
    await expect(schedule).toContainText('No backup, hidden until');
    await shot('backups-hidden');
    await panel.locator('#show-backup').press('Enter');
    await expect(schedule).toHaveText('No backup');
    await expect(panel.locator('#hide-backup')).toBeFocused();
    await choose(page, panel.locator('#hide-backup'), 'keep');
    await expect(schedule).toHaveText('No backup, hidden');
    await shot('backups-kept');
    expect(errors).toEqual([]);
  });
}

// What is read again while a menu is open does not close it.
test('an open menu stays open while the page reads again', async ({ page }) => {
  await page.goto(root + '/');
  const button = page.locator('[data-hide]:visible').first();
  await button.press('Enter');
  const menu = page.locator(`#${await button.getAttribute('aria-controls')}`);
  await expect(menu).toBeVisible();
  // Longer than the Dashboard waits between reads.
  await page.waitForTimeout(7000);
  await expect(menu).toBeVisible();
});

test('a message that changed or is gone is not hidden', async ({ page }) => {
  await page.goto(root + '/attention');
  const menu = row(page, 'sandbox').locator('[data-hide-keys]');
  await menu.evaluate(element => { element.dataset.hideKeys = 'gone'; });
  await choose(page, row(page, 'sandbox').locator('[data-hide]'), 'keep');
  await expect(page.locator('#toasts .ui-alert')).toContainText('nothing was hidden');
  await expect(row(page, 'sandbox')).toHaveCount(1);
  await expect(hidden(page)).toHaveCount(0);
});
