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

for (const theme of ['dark', 'light']) {
  for (const [label, size] of [['desktop', { width: 1440, height: 900 }], ['mobile', { width: 390, height: 850 }]]) {
    test(`a job is chosen, reviewed, and retried only when the host asks for it: ${theme} ${label}`, async ({ page }, testInfo) => {
      await page.emulateMedia({ colorScheme: theme });
      await page.setViewportSize(size);
      // The fixture cannot evaluate this recipe, so its jobs are unknown.
      // At phone width Run job is in the sheet behind More.
      const runJob = async () => {
        if (size.width <= 680) await page.getByRole('group', { name: 'Stack actions' }).getByRole('button', { name: 'More' }).click();
        await page.locator('#host-job-button').click();
      };
      await page.goto(new URL(stackPath('observability'), baseURL).href);
      await runJob();
      await expect(page.locator('#host-job-form [data-jobs-unknown]')).toBeVisible();
      await expect(page.locator('#host-job-form select')).toHaveCount(0);
      await page.goto(new URL(stackPath('homepage'), baseURL).href);
      const fits = async () => expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(size.width);
      const form = page.locator('#host-job-form');
      await expect(form).toBeHidden();
      const open = page.locator('#host-job-button');
      await runJob();
      await expect(open).toHaveAttribute('aria-expanded', 'true');
      const name = form.getByLabel('Job');
      await expect(name).toBeFocused();
      await expect(name.locator('option')).toHaveText(['migrate', 'seed']);
      await fits();
      const plan = form.getByRole('button', { name: 'Plan job' });
      const result = page.locator('#plan-result');

      await plan.click();
      await expect(page.getByRole('tab', { name: 'Plan', exact: true })).toHaveAttribute('aria-selected', 'true');
      const review = result.locator('[data-host-review]');
      await expect(review.getByRole('heading', { name: 'Run job migrate', exact: true })).toBeVisible();
      await expect(review).toContainText('job migrate');
      await expect(review.locator('[data-host-job-retry]')).toHaveCount(0);
      await expect(review.getByRole('button', { name: 'Run job on this host' })).toBeVisible();
      await fits();

      await name.selectOption('seed');
      await plan.click();
      await expect(result.locator('[data-host-retry-offer]')).toContainText('may already have run');
      await fits();
      await page.screenshot({ path: testInfo.outputPath(`job-retry-offer-${theme}-${label}.png`) });
      await result.getByRole('button', { name: 'Plan a retry' }).click();
      await expect(review.locator('[data-host-job-retry]')).toBeVisible();
      await expect(review.getByRole('button', { name: 'Run again on this host' })).toBeVisible();
      // The retry was that one request: planning again asks without it.
      await plan.click();
      await expect(result.locator('[data-host-retry-offer]')).toBeVisible();
      await fits();
      await page.screenshot({ path: testInfo.outputPath(`job-${theme}-${label}.png`) });
    });
  }
}
