const { test, expect } = require('@playwright/test');
const fs = require('node:fs');
const path = require('node:path');

// Routines: the list, a routine's page and its form, on the routines fixture
// (cmd/brine-fixture-hosts --containers --routines): the real service over
// synthetic stacks. The seeded routines are only read; what is run or changed is
// made here.
const base = process.env.BRINE_ROUTINES_BASE_URL;
const password = process.env.BRINE_VISUAL_PASSWORD;
test.skip(!base || !password, 'Routines fixture required');

const shots = process.env.BRINE_SHOTS_DIR;
async function snap(page, name) { if (shots) { fs.mkdirSync(shots, { recursive: true }); await page.screenshot({ path: path.join(shots, name + '.png'), fullPage: true, animations: 'disabled' }); } }
const noSideScroll = async page => expect(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)).toBeLessThanOrEqual(0);

// One sign-in for the file: the fixture limits them.
let cookies;
async function open(page, to) {
  if (cookies) await page.context().addCookies(cookies);
  else {
    await page.goto(new URL('/login', base).href);
    await page.getByLabel('Username').fill('admin');
    await page.getByLabel('Password').fill(password);
    await page.getByRole('button', { name: /sign in|log in/i }).click();
    await page.waitForURL(url => url.pathname !== '/login');
    cookies = await page.context().cookies();
  }
  await page.goto(new URL(to, base).href);
}

const saved = url => /^\/routines\/(?!new$)[^/]+$/.test(url.pathname);
const step = (page, n) => page.locator('[data-steps] > [data-step]').nth(n);
const chips = (page, n) => step(page, n).locator('[data-chip]');
const items = page => page.locator('[data-item]');
const states = async (page, want) => expect.poll(() => items(page).evaluateAll(all => all.map(one => one.dataset.state)), { timeout: 15000 }).toEqual(want);

// pick ticks stacks in a step's menu, by keyboard.
async function pick(page, n, ...names) {
  const plus = step(page, n).locator('[data-opens]');
  await plus.press('Enter');
  for (const name of names) await step(page, n).locator(`[data-pick] input[data-name="${name}"]`).press('Space');
  await page.keyboard.press('Escape');
  await expect(plus).toBeFocused();
}

// make saves a routine of one step over the stacks.
async function make(page, name, action, ...stacks) {
  await open(page, '/routines/new');
  await page.locator('#routine-name').fill(name);
  await step(page, 0).locator('[data-step-action]').selectOption(action);
  await pick(page, 0, ...stacks);
  await page.locator('#routine-save').press('Enter');
  await page.waitForURL(saved);
}

for (const theme of ['light', 'dark']) {
  for (const width of [1440, 390]) {
    test(`routines are listed and shown (${theme}, ${width}px)`, async ({ page }) => {
      await page.setViewportSize({ width, height: 900 });
      await page.addInitScript(t => localStorage.setItem('theme', t), theme);
      await open(page, '/routines');
      const nightly = page.locator('[data-routine="nightly"]');
      await expect(nightly.locator('[data-summary]')).toHaveText('4 backups, 1 job');
      await expect(nightly.locator('[data-schedule]')).toHaveText('Daily 04:00 UTC');
      await expect(nightly.locator('.ui-runmarks a')).toHaveCount(10);
      // The newest is at the right.
      await expect(nightly.locator('.ui-runmarks a').last()).toHaveAttribute('href', '/routines/nightly?run=n0');
      await expect(nightly.locator('.ui-runmarks a').last()).toHaveAttribute('aria-label', /failed/);
      await expect(page.locator('[data-routine="update"] [data-summary]')).toHaveText('Update 4 stacks');
      await expect(page.locator('#routine-new')).toBeVisible();
      await noSideScroll(page);
      await snap(page, `list-${theme}-${width}`);

      await nightly.locator('a[href="/routines/nightly"]').press('Enter');
      await states(page, ['succeeded', 'failed', 'succeeded', 'succeeded', 'succeeded']);
      await expect(page.locator('#routine-plan')).toBeVisible();
      await expect(page.locator('#routine-continue')).toBeVisible();
      await expect(page.locator('#routine-run')).toHaveCount(0);
      await expect(page.locator('#routine-stop')).toHaveCount(0);
      const failed = items(page).nth(1).locator('.ui-opens');
      await failed.press('Enter');
      await expect(failed).toHaveAttribute('aria-expanded', 'true');
      await expect(items(page).nth(1).getByRole('link')).toBeVisible();
      await expect(failed).toHaveCSS('outline-style', 'none');
      await expect(items(page).nth(1).locator('.ui-rail-card')).toHaveCSS('outline-style', 'solid');
      await noSideScroll(page);
      await snap(page, `failed-${theme}-${width}`);
      // A column of the grid shows that run.
      await page.locator('.ui-rungrid tfoot a[href$="run=n1"]').press('Enter');
      await states(page, ['succeeded', 'succeeded', 'succeeded', 'succeeded', 'succeeded']);
      await expect(page.locator('.ui-rungrid tfoot a[aria-current]')).toHaveAttribute('href', /run=n1$/);
      // Only the newest is continued.
      await expect(page.locator('#routine-continue')).toHaveCount(0);

      await open(page, '/routines/sync');
      await states(page, ['succeeded', 'failed', 'succeeded', 'running', 'planned']);
      await expect(page.locator('#routine-stop')).toBeVisible();
      await expect(page.locator('#routine-status')).toContainText('Running');
      await expect(page.locator('[data-routine-poll]')).toHaveCount(1);
      await noSideScroll(page);
      await snap(page, `running-${theme}-${width}`);

      await open(page, '/routines/update/edit');
      await expect(chips(page, 0)).toHaveText(['photos', 'documents', 'notes', 'mail']);
      await expect(page.locator('#routine-day')).toHaveValue('sun');
      await noSideScroll(page);
      await snap(page, `form-${theme}-${width}`);
    });
  }

  test(`a routine is planned, run, fails and is continued (${theme})`, async ({ page }) => {
    await page.addInitScript(t => localStorage.setItem('theme', t), theme);
    await make(page, `Refresh ${theme}`, 'update', 'photos', 'reports');
    await states(page, ['', '']);
    await expect(page.locator('#routine-run')).toHaveCount(0);

    await page.locator('#routine-plan').press('Enter');
    await states(page, ['planned', 'planned']);
    await expect(page.locator('#routine-plan')).toHaveCount(0);
    await expect(items(page).nth(0)).toContainText('update 1.118.0 → 1.119.1');
    await items(page).nth(0).locator('.ui-opens').press('Enter');
    await expect(items(page).nth(0).locator('[data-plan-diff]')).toContainText('example/photos:1.119.1');
    await snap(page, `plan-${theme}-1440`);
    await page.setViewportSize({ width: 390, height: 900 });
    await noSideScroll(page);
    await snap(page, `plan-${theme}-390`);
    await page.setViewportSize({ width: 1440, height: 900 });

    await page.locator('#routine-run').press('Enter');
    await expect(page.locator('#routine-stop')).toBeVisible();
    // The page follows the run to its end.
    await states(page, ['succeeded', 'failed']);
    await expect(page.locator('#routine-status')).toContainText('Failed');
    await expect(items(page).nth(1)).toContainText('disk full');
    await expect(page.locator('#routine-stop')).toHaveCount(0);
    await expect(page.locator('[data-routine-poll]')).toHaveCount(0);

    // What is left is planned again, and then run.
    await page.locator('#routine-continue').press('Enter');
    await states(page, ['planned']);
    await page.locator('#routine-run').press('Enter');
    await states(page, ['succeeded']);
    await expect(page.locator('#routine-status')).toContainText('Done');
    await expect(page.locator('.ui-rungrid tfoot a')).toHaveCount(2);
  });
}

test('a running routine is stopped, and then deleted', async ({ page }) => {
  await make(page, 'Hold', 'backup', 'archive', 'notes');
  await page.locator('#routine-plan').press('Enter');
  await page.locator('#routine-run').press('Enter');
  await states(page, ['running', 'planned']);
  // Nothing is edited or deleted under a run.
  await expect(page.locator('#routine-more')).toHaveCount(0);
  await page.locator('#routine-stop').press('Enter');
  // What is in flight ends by itself.
  await states(page, ['succeeded', 'not_run']);
  await expect(page.locator('#routine-status')).toContainText('Stopped');

  const name = page.url();
  await page.locator('#routine-more').press('Enter');
  await page.locator('#routine-delete').press('Enter');
  await page.locator('#confirm-modal').getByRole('button', { name: 'Delete routine' }).press('Enter');
  await page.waitForURL(url => url.pathname === '/routines');
  await expect(page.locator(`[data-routine="${new URL(name).pathname.split('/').pop()}"]`)).toHaveCount(0);
});

test('an opened row, the focus and the scroll stay while the panel reads itself again', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 420 });
  await open(page, '/routines/new');
  await page.locator('#routine-name').fill('Watch');
  await step(page, 0).locator('[data-step-action]').selectOption('backup');
  // This backup never ends, so the run is under way for the whole test.
  await pick(page, 0, 'mail');
  await page.locator('#routine-add-step').press('Enter');
  await step(page, 1).locator('[data-step-action]').selectOption('update');
  await pick(page, 1, 'shop');
  await page.locator('#routine-save').press('Enter');
  await page.waitForURL(saved);
  const panel = '/web' + new URL(page.url()).pathname;
  await page.locator('#routine-plan').press('Enter');
  await page.locator('#routine-run').press('Enter');
  await states(page, ['running', 'planned']);

  let reads = 0;
  page.on('request', r => { if (new URL(r.url()).pathname.includes('/items/')) reads++; });
  const opener = items(page).nth(1).locator('.ui-opens');
  await opener.press('Enter');
  const diff = items(page).nth(1).locator('[data-plan-diff]');
  await expect(diff).toContainText('example/shop:1.119.1');
  await diff.evaluate(el => { el.dataset.kept = 'yes'; });
  await opener.focus();
  await page.evaluate(() => scrollTo(0, document.documentElement.scrollHeight));
  const at = await page.evaluate(() => scrollY);
  expect(at).toBeGreaterThan(0);

  for (let i = 0; i < 2; i++) await page.waitForResponse(r => new URL(r.url()).pathname === panel, { timeout: 10000 });
  await expect(opener).toHaveAttribute('aria-expanded', 'true');
  await expect(opener).toBeFocused();
  await expect(diff).toHaveAttribute('data-kept', 'yes');
  expect(await page.evaluate(() => scrollY)).toBe(at);
  expect(reads).toBe(1);
});

for (const [theme, width] of [['light', 1440], ['dark', 390]]) {
  test(`the form is used by keyboard (${theme}, ${width}px)`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    await page.addInitScript(t => localStorage.setItem('theme', t), theme);
    await open(page, '/routines');
    await page.locator('#routine-new').press('Enter');
    await expect(page.locator('#routine-name')).toBeFocused();
    await expect(page.locator('#routine-at')).toBeHidden();

    // What is missing is said at its field.
    await page.locator('#routine-name').fill(`Nightly ${width}`);
    await page.locator('#routine-save').press('Enter');
    await expect(page.locator('#add-0-wrong')).toBeVisible();
    await expect(page.locator('#add-0')).toHaveAttribute('aria-invalid', 'true');

    await page.locator('#routine-day').selectOption('daily');
    await page.locator('#routine-at').fill('02:30');
    await step(page, 0).locator('[data-step-action]').selectOption('restart');
    await pick(page, 0, 'documents', 'photos');
    await expect(page.locator('#add-0-wrong')).toHaveCount(0);
    // In the order they were chosen.
    await expect(chips(page, 0)).toHaveText(['documents', 'photos']);
    await chips(page, 0).first().locator('button').press('Enter');
    await expect(chips(page, 0)).toHaveText(['photos']);
    await expect(chips(page, 0).locator('button')).toBeFocused();

    const add = page.locator('#routine-add-step');
    await add.press('Enter');
    await expect(step(page, 1).locator('[data-step-action]')).toBeFocused();
    await step(page, 1).locator('[data-step-action]').selectOption('job');
    await expect(step(page, 1).locator('[data-step-stacks]')).toBeHidden();
    await step(page, 1).locator('[data-step-jobs] select').selectOption({ index: 1 });
    await step(page, 1).locator('[id^="fails-"]').selectOption('continue');

    // A step keeps the focus on the button that moved it.
    const up = step(page, 1).locator('[data-step-up]');
    await up.press('Enter');
    await expect(step(page, 0).locator('[data-step-action]')).toHaveValue('job');
    await expect(step(page, 0).locator('[data-step-up]')).toBeFocused();
    await expect(step(page, 0).locator('[data-step-up]')).toHaveAttribute('aria-label', 'Move step 1 up');
    await step(page, 0).locator('[data-step-down]').press('Enter');
    await expect(step(page, 1).locator('[data-step-action]')).toHaveValue('job');

    await add.press('Enter');
    await step(page, 2).locator('[data-step-remove]').press('Enter');
    await expect(step(page, 2)).toHaveCount(0);
    await expect(step(page, 1).locator('[data-step-action]')).toBeFocused();
    await noSideScroll(page);
    await snap(page, `form-new-${theme}-${width}`);

    await page.locator('#routine-save').press('Enter');
    await page.waitForURL(saved);
    await states(page, ['', '']);
    await expect(items(page).nth(0)).toContainText('photos');
    await expect(items(page).nth(1)).toContainText('job copy');

    await page.locator('#routine-more').press('Enter');
    await page.locator('#routine-edit').press('Enter');
    await expect(page.locator('#routine-at')).toHaveValue('02:30');
    await expect(chips(page, 0)).toHaveText(['photos']);
    await expect(step(page, 1).locator('[id^="fails-"]')).toHaveValue('continue');
  });
}
