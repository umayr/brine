const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

// The changed lines of a stack's files, in its plan and on its Compose tab. The
// fixture's agent is synthetic; the files, their history and the deploy are its
// own.
const base = process.env.BRINE_BOUND_FILES_BASE_URL;
const overflow = page => page.evaluate(() => document.documentElement.scrollWidth - innerWidth);

// One sign-in for the file: the fixture limits them.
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
  await page.waitForURL(`**${path}`);
  cookies = await page.context().cookies();
}

test.describe.configure({ mode: 'serial' });

for (const theme of ['dark', 'light']) {
  for (const width of [390, 1440]) {
    test(`${theme}, ${width}px: changed lines in the plan and on the file tabs`, async ({ page }) => {
      const shot = name => page.screenshot({ path: `.shots/lines-${name}-${theme}-${width}.png`, fullPage: true });
      await page.setViewportSize({ width, height: 900 });
      await page.addInitScript(value => localStorage.setItem('theme', value), theme);
      await open(page, stackPath('monitoring'));

      await page.locator('#tab-Compose').click();
      const tab = name => page.locator(`#stack-source [data-file="${name}"]`).first();
      await expect(tab('prometheus.yml').locator('[data-line-count]')).toContainText('2 added, 2 removed');
      await expect(tab('disk.yml').locator('[data-line-count]')).toContainText('6 added');
      await expect(tab('compose.pkl').locator('[data-line-count]')).toHaveCount(0);
      expect(await overflow(page)).toBeLessThanOrEqual(0);
      // The strip of tabs scrolls on a phone.
      await tab('prometheus.yml').scrollIntoViewIfNeeded();
      await shot('tabs');

      await page.locator('#host-plan-button').click();
      const file = name => page.locator(`[data-plan-file="${name}"]`);
      // A short change is open, a long one folded.
      await expect(file('prometheus.yml').locator('pre')).toBeVisible();
      await expect(file('prometheus.yml').locator('pre')).toContainText('scrape_interval: 15s');
      await expect(file('alerts.yml').locator('pre')).toBeHidden();
      await expect(file('smtp.env')).toHaveText('Not shown: it may hold a secret');
      await expect(page.locator('[data-plan-diff]')).not.toContainText('synthetic-after');
      await expect(page.locator('[data-host-change-note]').first()).toHaveText('prometheus.yml +1');
      expect(await overflow(page)).toBeLessThanOrEqual(0);
      await shot('plan');

      const show = file('alerts.yml').getByRole('button', { name: 'Show' });
      await show.focus();
      await page.keyboard.press('Enter');
      await expect(file('alerts.yml').locator('pre')).toBeVisible();
      await expect(file('alerts.yml').locator('pre')).toContainText('warning: 29');
      expect(await overflow(page)).toBeLessThanOrEqual(0);
      await shot('open');
    });
  }
}
