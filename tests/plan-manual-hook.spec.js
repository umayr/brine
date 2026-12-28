const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

// Planning is an authenticated operation, so this runs against the signed-in fixture.
const baseURL = process.env.BRINE_VISUAL_BASE_URL;
const password = process.env.BRINE_VISUAL_PASSWORD;
test.skip(!baseURL, 'Set BRINE_VISUAL_BASE_URL to run the signed-in fixture checks');

// One sign-in for the whole file: the fixture throttles repeated logins.
let state;
test.beforeAll(async ({ browser }) => {
  if (!baseURL) return;
  const context = await browser.newContext();
  const page = await context.newPage();
  await page.goto(new URL('/login', baseURL).href);
  await page.getByLabel('Username').fill('admin');
  await page.getByLabel('Password').fill(password);
  await page.getByRole('button', { name: /sign in|log in/i }).click();
  await expect(page).toHaveURL(new URL('/', baseURL).href);
  state = await context.storageState();
  await context.close();
});
test.beforeEach(async ({ context }) => { if (state) await context.addCookies(state.cookies); });

// The fixture's agent plans homepage with two hooks, one of them manual, through
// the same reviewed flow every stack on this machine uses.
for (const theme of ['dark', 'light']) {
  for (const [label, size] of [['desktop', { width: 1440, height: 900 }], ['mobile', { width: 390, height: 850 }]]) {
    test(`the review marks a manual hook and leaves an ordinary hook alone: ${theme} ${label}`, async ({ page }, testInfo) => {
      await page.emulateMedia({ colorScheme: theme });
      await page.setViewportSize(size);
      await page.goto(new URL(stackPath('homepage'), baseURL).href);
      await page.locator('#host-plan-button').click();
      const review = page.locator('#plan-result [data-host-review]');
      await expect(review).toBeVisible();
      await expect(page.getByRole('tab', { name: 'Plan', exact: true })).toHaveAttribute('aria-selected', 'true');
      const hooks = review.locator('[data-plan-hook]');
      await expect(hooks).toHaveCount(2);
      const manual = hooks.filter({ hasText: 'seed' });
      await expect(manual).toHaveText(/^\s*run first\s*job seed\s*manual\s*$/);
      const ordinary = hooks.filter({ hasText: 'migrate' });
      await expect(ordinary).toHaveText(/^\s*run first\s*job migrate\s*$/);
      const box = await review.boundingBox();
      expect(box.x + box.width).toBeLessThanOrEqual(size.width);
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(size.width);
      await page.screenshot({ path: testInfo.outputPath(`manual-hook-${theme}-${label}.png`) });
    });
  }
}
