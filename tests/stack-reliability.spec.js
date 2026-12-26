const { test, expect } = require('@playwright/test');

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

test('an app that waits for its storage says so, and has its own setting', async ({ page }, info) => {
  await open(page, '/stacks');
  await expect(page.locator('#stack-row-photos')).toContainText('waits for its storage');
  await looks(page, 'list', info, async () => {});
  await page.goto(`${base}/stacks/photos`);
  const line = page.locator('#stack-reliability');
  const edit = line.locator('summary');
  await looks(page, 'waiting', info, async () => {
    await page.locator('#stack-details > summary').click();
    await expect(line).toContainText('Waiting for storage: web');
    await expect(page.locator('main')).toContainText('web waits for its storage');
    await expect(page.getByRole('button', { name: 'Hold until storage is there' })).toHaveCount(0);
    await edit.focus();
    await page.keyboard.press('Enter');
    await expect(line.getByLabel('Restart when unhealthy')).toBeVisible();
  });
  await line.getByLabel('Restart when unhealthy').selectOption('on');
  await line.getByLabel('Tries').fill('1');
  await line.getByLabel('Tries').press('Enter');
  await expect(line).toContainText('Restart when unhealthy: after 5 min, 1 try');
  // Until htmx has taken the new form, a submit would load the page instead.
  await expect(line).not.toHaveClass(/htmx-added/);
  await expect(edit).toBeFocused();
  await page.keyboard.press('Enter');
  await line.getByLabel('Restart when unhealthy').selectOption('');
  await line.getByLabel('Tries').fill('');
  await line.getByRole('button', { name: 'Save' }).press('Enter');
  await expect(line).toContainText('Restart when unhealthy: off');
});

test('an app from before is held back by a reviewed recreate', async ({ page }, info) => {
  await open(page, '/stacks/music');
  await page.locator('#stack-details > summary').click();
  await page.getByRole('button', { name: 'Hold until storage is there' }).focus();
  await page.keyboard.press('Enter');
  await expect(page.locator('#tab-Plan')).toHaveAttribute('aria-selected', 'true');
  const plan = page.locator('#plan-result');
  await expect(plan.locator('[data-plan-heading]')).toBeFocused();
  await expect(plan.locator('[data-host-recreates]')).toBeVisible();
  // Another choice plans again and still recreates.
  const rollback = plan.getByRole('checkbox', { name: 'Roll back if it fails' });
  await rollback.focus();
  await Promise.all([page.waitForResponse('**/host/plan'), page.keyboard.press('Space')]);
  await expect(rollback).not.toBeChecked();
  await expect(plan.locator('[data-host-recreates]')).toBeVisible();
  for (const width of [390, 1440]) {
    await page.setViewportSize({ width, height: 900 });
    expect(await overflow(page)).toBeLessThanOrEqual(0);
    await page.screenshot({ path: process.env.BRINE_SHOTS ? `.shots/hold-${width}.png` : info.outputPath(`hold-${width}.png`), fullPage: true });
  }
});
