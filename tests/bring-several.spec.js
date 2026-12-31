const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

// Another tool's Compose projects on this machine: "shop" (db, web, worker),
// "blog", "lab", which uses what Dill cannot do, and "media", the name of a
// stack that exists.
const base = process.env.BRINE_BRING_SEVERAL_BASE_URL;
const fits = page => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth);

// One sign-in for the file: the server limits them.
let cookies;
async function open(page, path) {
  if (cookies) {
    await page.context().addCookies(cookies);
    await page.goto(base + path);
    return;
  }
  await page.goto(`${base}/login?next=${encodeURIComponent(path)}`);
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL(url => url.pathname === path);
  cookies = await page.context().cookies();
}

test.describe.configure({ mode: 'serial' });

test('Settings hold what a stack brought in starts with', async ({ page }) => {
  await open(page, '/settings/general');
  const section = page.getByRole('region', { name: 'Stacks made from running apps' });
  await expect(section.getByLabel('Roll back an automatic deploy that fails')).toBeChecked();
  await expect(section.getByLabel('Update by itself')).not.toBeChecked();
  await expect(section.getByLabel('From')).toBeHidden();
  await section.getByLabel('Update by itself').press('Space');
  await section.getByLabel('Patch').press('Space');
  await section.getByLabel('Time zone').fill('Nowhere/None');
  await section.getByRole('button', { name: 'Save' }).press('Enter');
  await expect(section.locator('#brought-in-status')).toContainText('Nothing was saved.');
  await section.getByLabel('Time zone').fill('Europe/London');
  await section.getByLabel('Wait, in days').fill('3');
  await section.getByRole('button', { name: 'Save' }).press('Enter');
  await expect(section.locator('#brought-in-status')).toContainText('Saved.');
  await page.reload();
  await expect(section.getByLabel('Time zone')).toHaveValue('Europe/London');
  await expect(section.getByLabel('Patch')).toBeChecked();
  await expect(section.getByLabel('Wait, in days')).toHaveValue('3');
});

// An app that was brought in whole is not offered again. So each pass first takes
// part of "shop", which leaves it offered, and only the last one makes the
// stacks of several apps.
for (const [theme, width, make] of [['dark', 1440, false], ['light', 390, true]]) {
  test.describe(`${theme}, ${width}px`, () => {
    test.beforeEach(async ({ page }) => {
      await page.setViewportSize({ width, height: 900 });
      await page.addInitScript(value => localStorage.setItem('theme', value), theme);
    });
    const shot = (page, name) => page.screenshot({ path: `.shots/bring-${name}-${theme}-${width}.png`, fullPage: true });

    test('part of an app is chosen by keyboard, and says what it shares', async ({ page }) => {
      await open(page, '/containers');
      await page.locator('#containers-body').getByRole('button', { name: /^shop/ }).press('Enter');
      await page.getByRole('link', { name: 'Bring shop into Brine' }).press('Enter');
      const result = page.locator('#bring-result');
      const services = result.getByRole('group', { name: 'Services for this stack' });
      await expect(services.getByRole('checkbox')).toHaveCount(3);
      // worker is linked to db: they cannot be split.
      await services.getByRole('checkbox', { name: 'worker' }).press('Space');
      await expect(result).toContainText('worker is linked to db. Choose both or neither.');
      await expect(result.locator('[data-create-submit]')).toHaveCount(0);
      await expect(services.getByRole('checkbox', { name: 'worker' })).toBeFocused();
      await shot(page, 'together');
      await services.getByRole('checkbox', { name: 'worker' }).press('Space');
      await services.getByRole('checkbox', { name: 'web' }).press('Space');
      await expect(result).toContainText('Network shop_default. Used by db, worker, and outside this stack by web.');
      await expect(result).toContainText('web is left behind and depends on db');
      await expect(result).toContainText('Made by Compose: shop_default');
      await expect(result.getByRole('textbox', { name: 'Contents of compose.pkl' })).toContainText('shop_default');
      expect(await fits(page)).toBe(true);
      await shot(page, 'part');

      await page.getByRole('textbox', { name: 'Stack name' }).fill(`data-${width}`);
      await page.locator('#bring-refresh').press('Enter');
      await expect(services.getByRole('checkbox', { name: 'web' })).not.toBeChecked();
      await expect(result).toContainText('outside this stack by web');
      await result.getByLabel('Update by itself').press('Space');
      await result.locator('[data-create-submit]').press('Enter');
      await expect(page).toHaveURL(new RegExp(`${stackPath(`data-${width}`)}\\?brought=shop&service=db&service=worker$`));
      await expect(page.getByRole('status').filter({ hasText: 'Next: move the app over' })).toContainText('Take these services out of the Compose file');
      await shot(page, 'next');
    });

    test('several apps are chosen, reviewed and made by keyboard', async ({ page }) => {
      await open(page, '/stacks/new');
      await page.getByRole('button', { name: /^Bring in .*running$/ }).press('Enter');
      const what = page.getByRole('region', { name: 'Bring in what runs' });
      for (const app of ['blog', 'lab', 'media', 'shop']) await expect(what.getByRole('checkbox', { name: app })).toBeChecked();
      expect(await fits(page)).toBe(true);
      await shot(page, 'list');
      await what.getByRole('button', { name: 'Review 4' }).press('Enter');

      const shop = page.getByRole('region', { name: 'shop', exact: true });
      const lab = page.getByRole('region', { name: 'lab Blocked' });
      const media = page.getByRole('region', { name: 'media', exact: true });
      await expect(lab).toContainText('adds every capability');
      await expect(media).toContainText('A stack named media exists. Choose another name.');
      await expect(shop).toContainText('POSTGRES_PASSWORD');
      await expect(page.locator('body')).not.toContainText('synthetic-fixture-password');
      await expect(shop.locator('pre')).toBeHidden();
      await shop.getByRole('button', { name: 'compose.pkl' }).press('Enter');
      await expect(shop.locator('pre')).toContainText('name = "shop"');
      // What Settings hold is offered here.
      await expect(page.getByLabel('Update by itself')).toBeChecked();
      await expect(page.getByLabel('Time zone')).toHaveValue('Europe/London');
      expect(await fits(page)).toBe(true);
      await shot(page, 'review');
      if (!make) return;

      await page.getByRole('region', { name: 'blog', exact: true }).getByLabel('Stack name').fill(`blog-${width}`);
      await shop.getByLabel('Stack name').fill(`shop-${width}`);
      await page.getByRole('button', { name: 'Make 3 stacks' }).press('Enter');
      const made = page.getByRole('list', { name: 'What became of each app' });
      await expect(made.getByRole('listitem')).toHaveCount(4);
      await expect(made).toContainText('A stack named media exists.');
      await expect(made.getByRole('link', { name: `shop-${width}` })).toBeVisible();
      await expect(page.getByRole('link', { name: 'Review rest' })).toHaveAttribute('href', /project=lab&project=media/);
      expect(await fits(page)).toBe(true);
      await shot(page, 'made');

      await made.getByRole('link', { name: `blog-${width}` }).press('Enter');
      await expect(page.getByRole('status').filter({ hasText: 'Next: move the app over' })).toContainText('tick Take over');
      await page.goto(`${base}${stackPath(`blog-${width}`)}`);
      await expect(page.locator('[data-update-rule-text]')).toContainText('Europe/London');
      await expect(page.locator('[data-update-rule-text]')).toContainText('waits 3 days');
      await page.goto(`${base}/containers`);
      await expect(page.locator('#containers-body').getByRole('button', { name: /^shop/ })).toBeVisible();
      await expect(page.getByRole('link', { name: 'Bring shop into Brine' })).toHaveCount(0);
    });
  });
}
