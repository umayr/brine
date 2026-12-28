const { test, expect } = require('@playwright/test');
const { testURL } = require('./helpers/ports.cjs');
const { expectResources } = require('./helpers/resources.cjs');
const { stackPath } = require('./helpers/stack.cjs');

// Its own fixture: it makes and removes networks, and a plan misses one.
const base = testURL(131, '');

test.describe.configure({ mode: 'serial' });

// One sign-in for the file: the server limits them.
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

// Before the tests that make and remove networks.
test('says what is used, what is not, and offers to remove only a network that nothing uses', async ({ page }) => {
  await open(page, '/resources/networks');
  await expectResources(page, { container: 'grafana', network: 'fixture-net', volume: 'fixture-data', unusedNetwork: 'byhand', unusedVolume: 'fixture-unused' });
});

for (const theme of ['light', 'dark']) {
  for (const width of [1440, 390]) {
    test(`the New network dialog fits, ${theme} at ${width}`, async ({ page }) => {
      await page.setViewportSize({ width, height: 900 });
      await page.addInitScript(value => localStorage.setItem('theme', value), theme);
      await open(page, '/resources/networks');
      await page.getByRole('button', { name: 'New network' }).click();
      const dialog = page.getByRole('dialog', { name: 'New network' });
      await dialog.getByText('More', { exact: true }).click();
      await expect(dialog.getByLabel('Subnet')).toBeVisible();
      await page.screenshot({ path: `.shots/network-new-${theme}-${width}.png` });
      // The first Escape closes More, the second the dialog.
      await page.keyboard.press('Escape');
      await expect(dialog.locator('#network-subnet')).toBeHidden();
      await page.keyboard.press('Escape');
      await expect(dialog).toHaveCount(0);
      await page.screenshot({ path: `.shots/networks-${theme}-${width}.png`, fullPage: true });
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
    });
  }
}

test('a Plan that misses a network makes it and plans again', async ({ page }) => {
  await open(page, stackPath('homepage'));
  await page.getByRole('button', { name: /^Plan/ }).first().click();
  const offer = page.locator('[data-host-network-offer] [hx-get]');
  await expect(offer).toBeVisible();
  await page.screenshot({ path: '.shots/network-plan.png' });
  await offer.press('Enter');
  const dialog = page.getByRole('dialog', { name: 'New network' });
  await expect(dialog.getByLabel('Name')).toHaveValue('shared');
  await dialog.locator('button[type=submit]').press('Enter');
  await expect(dialog).toHaveCount(0);
  await expect(page.locator('#plan-result [data-host-review]')).toBeVisible();
});

test('by keyboard: a refusal is said, and a network made elsewhere needs its name', async ({ page }) => {
  await open(page, '/resources/networks');
  await page.getByRole('button', { name: 'New network' }).press('Enter');
  const dialog = page.getByRole('dialog', { name: 'New network' });
  await expect(dialog.getByLabel('Name')).toBeFocused();
  await page.keyboard.type('byhand');
  await page.keyboard.press('Enter');
  await expect(dialog.getByRole('alert')).toContainText('already has a network byhand');
  await page.keyboard.press('Escape');

  await page.getByRole('button', { name: 'Remove network byhand' }).press('Enter');
  const confirm = page.locator('#confirm-modal');
  await confirm.getByRole('textbox').fill('wrong');
  await page.keyboard.press('Enter');
  await expect(confirm).toContainText('That is not the name');
  await confirm.getByRole('textbox').fill('byhand');
  await page.screenshot({ path: '.shots/network-remove.png' });
  await page.keyboard.press('Enter');
  await expect(page.locator('[data-network="byhand"]')).toHaveCount(0);
});
