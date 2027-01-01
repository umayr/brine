const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

// The rollback fixture's "photos" waits for storage that is late, and "music"
// was deployed before Brine held apps back. Nothing is run on an engine.
const base = process.env.BRINE_ROLLBACK_BASE_URL;
const overflow = page => page.evaluate(() => document.documentElement.scrollWidth - innerWidth);

// One sign-in for the file: the fixture limits them, and other specs sign in to
// it too.
let cookies;
async function open(page, path) {
  if (cookies) {
    await page.context().addCookies(cookies);
    await page.goto(`${base}${path}`);
    return;
  }
  await page.goto(`${base}/login?next=${encodeURIComponent(path)}`);
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL(`**${path}`);
  cookies = await page.context().cookies();
}
async function looks(page, name, info, check) {
  for (const theme of ['dark', 'light']) {
    for (const width of [390, 1440]) {
      await page.setViewportSize({ width, height: 900 });
      await page.evaluate(value => localStorage.setItem('theme', value), theme);
      await page.reload();
      await check();
      expect(await overflow(page)).toBeLessThanOrEqual(0);
      const path = process.env.BRINE_SHOTS ? `.shots/${name}-${theme}-${width}.png` : info.outputPath(`${name}-${theme}-${width}.png`);
      await page.screenshot({ path, fullPage: true });
    }
  }
}

test.describe.configure({ mode: 'serial' });

test('the settings for all stacks are set by keyboard', async ({ page }, info) => {
  await open(page, '/settings/reliability');
  const start = page.getByRole('checkbox', { name: 'Start apps when storage is back' });
  const restart = page.getByRole('checkbox', { name: 'Restart unhealthy apps' });
  const result = page.locator('#reliability-result');
  await expect(start).toBeChecked();
  await expect(restart).not.toBeChecked();
  await looks(page, 'settings', info, async () => {
    // On a phone the menu is closed behind its button.
    await expect(page.locator('#settings-nav a[href="/settings/reliability"]')).toHaveAttribute('aria-current', 'page');
  });
  await restart.focus();
  await page.keyboard.press('Space');
  await page.keyboard.press('Tab'); // the help of the next field
  await page.keyboard.press('Tab');
  await expect(page.getByLabel('Unhealthy for')).toBeFocused();
  await page.keyboard.press('ControlOrMeta+a');
  await page.keyboard.type('7');
  await page.keyboard.press('Enter');
  await expect(result).toHaveText('Saved.');
  await page.reload();
  await expect(restart).toBeChecked();
  await expect(page.getByLabel('Unhealthy for')).toHaveValue('7');
  await restart.focus();
  await page.keyboard.press('Space');
  await page.getByLabel('Unhealthy for').fill('5');
  await page.keyboard.press('Enter');
  await expect(result).toHaveText('Saved.');
});

test('the foundations are shown as chips in order and chosen, moved and removed by keyboard', async ({ page }, info) => {
  await open(page, '/settings/reliability');
  const row = page.locator('#foundations-row');
  const chips = row.locator('.foundation-chips li .foundation-chip');
  await expect(row.locator('#foundations-label')).toHaveText('Foundations');
  await row.locator('#foundations-label').hover();
  await expect(page.getByRole('tooltip')).toHaveText('Start first, stop and update last');
  await page.mouse.move(0, 0);

  // No foundations: its picker is open.
  await expect(row.getByRole('button', { name: 'Choose stacks' })).toHaveAttribute('aria-expanded', 'true');
  for (const name of ['music', 'photos']) {
    const box = row.getByRole('checkbox', { name });
    await box.focus();
    await page.keyboard.press('Space');
  }
  await row.getByRole('button', { name: 'Save stacks' }).press('Enter');
  await expect(chips).toHaveText([/music/, /photos/]);
  await expect(row.getByRole('button', { name: 'Choose stacks' })).toHaveAttribute('aria-expanded', 'false');

  // Moving keeps the keyboard on the button.
  const up = row.getByRole('button', { name: 'Move photos up' });
  await up.press('Enter');
  await expect(chips).toHaveText([/photos/, /music/]);
  await expect(up).toBeFocused();
  await looks(page, 'foundations', info, async () => { await expect(chips).toHaveText([/photos/, /music/]); });

  // Remove one and then the other, leaving the fixture as it was found.
  const choose = row.getByRole('button', { name: 'Choose stacks' });
  const openPicker = async () => {
    if ((await choose.getAttribute('aria-expanded')) !== 'true') await choose.press('Enter');
    await expect(choose).toHaveAttribute('aria-expanded', 'true');
  };
  const toggle = async name => {
    const box = row.getByRole('checkbox', { name });
    await box.focus();
    await page.keyboard.press('Space');
  };
  await openPicker();
  await toggle('music');
  await row.getByRole('button', { name: 'Save stacks' }).press('Enter');
  await expect(chips).toHaveText([/photos/]);
  await openPicker();
  await toggle('photos');
  await row.getByRole('button', { name: 'Save stacks' }).press('Enter');
  await expect(chips).toHaveCount(0);
  await expect(choose).toHaveAttribute('aria-expanded', 'true');
});

test('the time zone of job schedules is set and cleared by keyboard', async ({ page }) => {
  await open(page, '/settings/reliability');
  const zone = page.locator('#time-zone'), result = page.locator('#time-zone-result');
  await expect(zone).toHaveValue('');
  await expect(zone).toHaveAttribute('placeholder', /./);
  await zone.fill('Berlin');
  await zone.press('Enter');
  await expect(result).toContainText('Nothing was changed.');
  await zone.fill('Europe/Berlin');
  await zone.press('Enter');
  await expect(result).toContainText('Europe/Berlin');
  await page.reload();
  await expect(zone).toHaveValue('Europe/Berlin');
  await zone.fill('');
  await zone.press('Enter');
  await expect(result).toContainText('Saved.');
  await page.reload();
  await expect(zone).toHaveValue('');
});

test('an app that waits for its storage says so, and has its own setting', async ({ page }, info) => {
  await open(page, '/stacks');
  await expect(page.locator('#stack-row-photos')).toContainText('waiting for storage');
  await looks(page, 'list', info, async () => {});
  await page.goto(`${base}${stackPath('photos')}`);
  const line = page.locator('#stack-reliability');
  const edit = page.getByRole('button', { name: 'Change reliability' });
  const dialog = page.getByRole('dialog', { name: 'Reliability' });
  await looks(page, 'waiting', info, async () => {
    await expect(page.locator('#container-photos-web')).toContainText('waiting for storage');
    await page.locator('h1 .ui-opens').press('Enter');
    await expect(line).toContainText('Waiting for storage: web');
    await edit.focus();
    await page.keyboard.press('Enter');
    await expect(dialog.getByLabel('Restart when unhealthy')).toBeVisible();
    await expect(dialog.getByRole('button', { name: 'Hold until storage is there' })).toHaveCount(0);
  });
  await dialog.getByLabel('Restart when unhealthy').selectOption('on');
  await dialog.getByLabel('Tries').fill('1');
  await dialog.getByLabel('Tries').press('Enter');
  await expect(line).toContainText('Restarts, 1 try; starts with its storage');
  await expect(dialog).toBeHidden();
  await expect(edit).toBeFocused();
  await page.keyboard.press('Enter');
  await dialog.getByLabel('Restart when unhealthy').selectOption('');
  await dialog.getByLabel('Tries').fill('');
  await dialog.getByRole('button', { name: 'Save' }).press('Enter');
  await expect(line).toContainText('Starts with its storage');
  await expect(line).not.toContainText('Restarts');
});

test('an app from before is held back by a reviewed recreate', async ({ page }, info) => {
  await open(page, stackPath('music'));
  await page.locator('h1 .ui-opens').press('Enter');
  await page.getByRole('button', { name: 'Change reliability' }).press('Enter');
  await page.getByRole('button', { name: 'Hold until storage is there' }).focus();
  await page.keyboard.press('Enter');
  await expect(page.locator('#tab-Plan')).toHaveAttribute('aria-selected', 'true');
  const plan = page.locator('#plan-result');
  await expect(plan.locator('[data-plan-heading]')).toBeFocused();
  await plan.getByRole('button', { name: 'Details' }).press('Enter');
  await expect(plan.locator('[data-host-recreates]')).toBeVisible();
  // Another choice plans again and still recreates.
  const rollback = plan.getByRole('checkbox', { name: 'Roll back if it fails' });
  await rollback.focus();
  await Promise.all([page.waitForResponse('**/host/plan'), page.keyboard.press('Space')]);
  await expect(rollback).not.toBeChecked();
  await expect(plan.locator('[data-host-recreates]')).toBeAttached();
  for (const width of [390, 1440]) {
    await page.setViewportSize({ width, height: 900 });
    expect(await overflow(page)).toBeLessThanOrEqual(0);
    await page.screenshot({ path: process.env.BRINE_SHOTS ? `.shots/hold-${width}.png` : info.outputPath(`hold-${width}.png`), fullPage: true });
  }
});
