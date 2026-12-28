const { test, expect } = require('@playwright/test');
const fs = require('node:fs');
const path = require('node:path');

// The Runs pages (cmd/brine-fixture-hosts --containers --runs). The steps are
// invented and send nothing: one on "reports" fails, any other succeeds.
const base = process.env.BRINE_RUNS_BASE_URL;
const password = process.env.BRINE_VISUAL_PASSWORD;
test.skip(!base || !password, 'Runs fixture required');

const shots = process.env.BRINE_SHOTS_DIR;
async function snap(page, name) { if (shots) { fs.mkdirSync(shots, { recursive: true }); await page.screenshot({ path: path.join(shots, name + '.png'), fullPage: true }); } }
const noSideScroll = async (page) => expect(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)).toBeLessThanOrEqual(0);

async function open(browser, theme, width, options) {
  const context = await browser.newContext({ viewport: { width, height: 900 }, ...options });
  await context.addInitScript((t) => localStorage.setItem('theme', t), theme);
  const page = await context.newPage();
  await page.goto(new URL('/login', base).href);
  await page.getByLabel('Username').fill('admin');
  await page.getByLabel('Password').fill(password);
  await page.getByRole('button', { name: /sign in|log in/i }).click();
  await page.goto(new URL('/runs', base).href);
  return { page, context };
}

test('a new schedule starts with the browser\'s time zone', async ({ browser }) => {
  const { page, context } = await open(browser, 'light', 1440, { timezoneId: 'Europe/Paris' });
  await page.getByRole('link', { name: 'New run' }).click();
  await expect(page.locator('#run-zone')).toHaveValue('Europe/Paris');
  await context.close();
});

for (const [theme, width] of [['light', 1440], ['dark', 390]]) {
  test(`a run is saved, planned and run by keyboard (${theme}, ${width}px)`, async ({ browser }) => {
    const { page, context } = await open(browser, theme, width);
    const name = `evening ${width}`;
    await page.getByRole('link', { name: 'New run' }).press('Enter');
    await expect(page.getByRole('link', { name: 'New run' })).toHaveCount(0);
    await page.getByLabel('Name').fill(name);
    await page.getByLabel('Action').selectOption('restart');
    // Ticked in this order, then one is moved by its arrow.
    const pick = page.getByRole('group', { name: 'Stacks, in order' });
    for (const stack of ['reports', 'shop', 'media']) await pick.getByRole('checkbox', { name: new RegExp(`^${stack} on `) }).press('Space');
    const up = pick.getByRole('button', { name: /^Move shop on \S+ up$/ });
    await up.press('Enter');
    await expect(up).toBeFocused();
    await expect(up).toHaveAttribute('aria-disabled', 'true');
    await noSideScroll(page);
    await snap(page, `runs-new-${theme}-${width}`);
    await page.getByRole('button', { name: 'Save run' }).press('Enter');
    await expect(page.getByRole('heading', { name })).toBeVisible();

    await page.getByRole('button', { name: 'Plan run' }).press('Enter');
    const latest = page.getByRole('region', { name: 'Latest run' });
    await expect(latest.getByText('Planned, not started')).toBeVisible({ timeout: 10000 });
    await expect(latest.getByText('recreate container shop')).toBeVisible();
    await noSideScroll(page);
    await snap(page, `runs-planned-${theme}-${width}`);

    await page.locator('#run-start').press('Enter');
    await expect(latest.getByText('Stopped')).toBeVisible({ timeout: 10000 });
    const steps = latest.locator('.runs-step');
    await expect(steps.nth(0).getByRole('img', { name: 'Succeeded' })).toBeVisible();
    await expect(steps.nth(1)).toContainText('Failed');
    await expect(steps.nth(2)).toContainText('Not run');

    // A timestamp is relative, with the exact time on focus.
    const time = latest.locator('time').first();
    await time.focus();
    const exact = latest.locator('.exact-time').first();
    await expect(exact).toBeVisible();
    expect((await exact.boundingBox()).x).toBeGreaterThanOrEqual(0);
    await noSideScroll(page);
    await snap(page, `runs-stopped-${theme}-${width}`);

    await page.goto(new URL('/runs', base).href);
    await expect(page.getByRole('link', { name })).toBeVisible();
    await noSideScroll(page);
    await snap(page, `runs-list-${theme}-${width}`);

    await page.getByRole('link', { name }).press('Enter');
    await page.getByRole('button', { name: 'Edit run' }).press('Enter');
    await page.getByRole('button', { name: 'Delete run' }).press('Enter');
    await page.locator('#confirm-modal').getByRole('button', { name: 'Delete run' }).press('Enter');
    await expect(page).toHaveURL(new URL('/runs', base).href);
    await expect(page.getByRole('link', { name })).toHaveCount(0);
    await context.close();
  });
}
