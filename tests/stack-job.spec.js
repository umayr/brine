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
      // The host refuses a restart here for a job that has not run: the refusal offers to run it, by keyboard too.
      const open = page.locator('#plan-result [data-host-run-job]');
      const runJob = async () => {
        await page.locator('#host-restart-button').click();
        await open.focus();
        await page.keyboard.press('Enter');
      };
      // A list of jobs that cannot be read offers nothing to run.
      await page.route('**/homepage/jobs', route => route.abort());
      await page.goto(new URL(stackPath('homepage'), baseURL).href);
      await runJob();
      await expect(page.locator('#host-job-form')).toContainText('The jobs are unknown');
      await expect(page.locator('#host-job-form select')).toHaveCount(0);
      await page.unroute('**/homepage/jobs');
      await page.goto(new URL(stackPath('homepage'), baseURL).href);
      const fits = async () => expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(size.width);
      const form = page.locator('#host-job-form');
      await expect(form).toBeHidden();
      await expect(page.locator('#host-job-button')).toHaveCount(0);
      await runJob();
      await expect(open).toHaveAttribute('aria-expanded', 'true');
      const name = form.getByLabel('Job');
      await expect(name).toBeFocused();
      await expect(name.locator('option')).toHaveText(['migrate', 'seed']);
      // The job the host asked for is the one chosen.
      await expect(name).toHaveValue('seed');
      await fits();
      await page.screenshot({ path: testInfo.outputPath(`job-required-${theme}-${label}.png`) });
      await name.selectOption('migrate');
      const plan = form.getByRole('button', { name: 'Plan job' });
      const result = page.locator('#plan-result');

      await plan.click();
      await expect(page.getByRole('tab', { name: 'Plan', exact: true })).toHaveAttribute('aria-selected', 'true');
      const review = result.locator('[data-host-review]');
      await expect(review.getByRole('heading', { name: 'Run job migrate', exact: true })).toBeVisible();
      await expect(review).toContainText('job migrate');
      await expect(review.locator('[data-host-job-retry]')).toHaveCount(0);
      await expect(review.getByRole('button', { name: 'Run job on local' })).toBeVisible();
      await fits();

      await name.selectOption('seed');
      await plan.click();
      await expect(result.locator('[data-host-retry-offer]')).toContainText('may already have run');
      await fits();
      await page.screenshot({ path: testInfo.outputPath(`job-retry-offer-${theme}-${label}.png`) });
      await result.getByRole('button', { name: 'Plan a retry' }).click();
      await expect(review.locator('[data-host-job-retry]')).toBeVisible();
      await expect(review.getByRole('button', { name: 'Run again on local' })).toBeVisible();
      // The retry was that one request: planning again asks without it.
      await plan.click();
      await expect(result.locator('[data-host-retry-offer]')).toBeVisible();
      await fits();
      await page.screenshot({ path: testInfo.outputPath(`job-${theme}-${label}.png`) });
    });
  }
}
