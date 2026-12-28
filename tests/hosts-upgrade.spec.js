const { test, expect } = require('@playwright/test');

// Synthetic hosts whose agents are a release behind. "cabin" comes back
// upgraded, "porch" stays upgrading, "depot" went back and Compose manages "loft".
const base = process.env.BRINE_UPGRADES_BASE_URL;
test.skip(!base, 'Upgrades fixture required');

let cookies;
async function open(page, name, width = 1440, theme = 'dark') {
  await page.setViewportSize({ width, height: 900 });
  if (cookies) await page.context().addCookies(cookies);
  else {
    await page.goto(`${base}/login`);
    await page.getByLabel('Username', { exact: true }).fill('admin');
    await page.getByLabel('Password', { exact: true }).fill('fixture-only-not-a-secret');
    await page.getByRole('button', { name: 'Sign in', exact: true }).click();
    await page.waitForURL(`${base}/`);
    cookies = await page.context().cookies();
  }
  await page.addInitScript(t => localStorage.setItem('theme', t), theme);
  await page.goto(`${base}/hosts`);
  const id = await page.locator(`[data-host-rows] [data-host][data-name="${name}"]`).getAttribute('data-host');
  await page.goto(`${base}/hosts/${id}`);
}

const state = (page, words) => page.locator(`[data-host-state="${words}"]`);
const run = page => page.locator('[data-host-upgrade-run]');
const fits = async page => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);

test('a host is upgraded by keyboard, and is back', async ({ page }) => {
  await open(page, 'cabin');
  await expect(state(page, 'refused')).toBeVisible();
  // The alert says what is wrong; its Agent button leads to what is done about it.
  await state(page, 'refused').getByRole('link', { name: 'Agent' }).press('Enter');
  await expect(page.locator('#host-agent')).toBeInViewport();
  await run(page).focus();
  await page.keyboard.press('Enter');
  await expect(state(page, 'upgrading')).toBeVisible();
  await expect(run(page)).toHaveCount(0);
  // Done: nothing is wrong with it.
  await expect(page.locator('[data-host-state]')).toHaveCount(0, { timeout: 30000 });
});

test('one that stays upgrading says so', async ({ page }) => {
  await open(page, 'porch', 390, 'light');
  await run(page).click();
  await expect(state(page, 'upgrading')).toBeVisible();
  await fits(page);
});

test('one that went back says why, and can be tried again', async ({ page }) => {
  for (const [width, theme] of [[1440, 'dark'], [390, 'light']]) {
    await open(page, 'depot', width, theme);
    await expect(state(page, 'upgrade failed')).toBeVisible();
    await expect(page.locator('[data-host-upgrade-failed]')).toContainText('did not connect');
    await expect(run(page)).toBeVisible();
    await expect(page.locator('[data-host-upgrade]')).toBeHidden();
    await fits(page);
  }
});

test('one that cannot upgrade itself says what to do, with no command', async ({ page }) => {
  await open(page, 'loft', 390);
  await expect(state(page, 'refused')).toBeVisible();
  await expect(page.locator('[data-host-upgrade-note]')).toContainText('Compose');
  await expect(run(page)).toHaveCount(0);
  await expect(page.locator('[data-host-upgrade]')).toHaveCount(0);
  await fits(page);
});

test('the setting is on from the start and is saved', async ({ page }) => {
  await open(page, 'loft', 390);
  await page.goto(`${base}/settings/updates`);
  const box = page.locator('#upgrade-agents');
  await expect(box).toBeChecked();
  await fits(page);
  const save = page.getByRole('button', { name: 'Save', exact: true });
  for (const on of [false, true]) {
    await box.focus();
    await page.keyboard.press('Space');
    await save.press('Enter');
    await expect(page.locator('#updates-result')).toContainText('Saved.');
    await page.reload();
    await expect(box).toBeChecked({ checked: on });
  }
});
