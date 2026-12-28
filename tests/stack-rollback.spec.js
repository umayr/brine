const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

// Rollback and recovery on this machine, against a synthetic agent that reports
// both. Its apply answers a failed update with the previous containers back.
const base = process.env.BRINE_ROLLBACK_BASE_URL;
const choice = 'Roll back if it fails';
const overflow = page => page.evaluate(() => document.documentElement.scrollWidth - innerWidth);

// One sign-in for the file: the fixture limits them, and other specs sign in to
// it too.
let cookies;
async function open(page, stack) {
  if (cookies) {
    await page.context().addCookies(cookies);
    await page.goto(`${base}${stackPath(stack)}`);
    return;
  }
  await page.goto(`${base}/login?next=%2Fstacks%2Flocal%2F${stack}`);
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL(`**${stackPath(stack)}`);
  cookies = await page.context().cookies();
}

for (const theme of ['dark', 'light']) {
  for (const width of [390, 1440]) {
    test.describe(`${theme}, ${width}px`, () => {
      test.beforeEach(async ({ page }) => {
        await page.setViewportSize({ width, height: 900 });
        await page.addInitScript(value => localStorage.setItem('theme', value), theme);
      });

      test('rollback is on by default, and a failed update says the containers are back', async ({ page }) => {
        await open(page, 'homepage');
        await page.locator('#host-plan-button').click();
        const review = page.locator('[data-host-review]');
        const box = review.getByLabel(choice);
        await expect(box).toBeChecked();
        await box.click();
        await expect(review.getByLabel(choice)).not.toBeChecked();
        await review.getByLabel(choice).click();
        await expect(review.getByLabel(choice)).toBeChecked();
        expect(await overflow(page)).toBeLessThanOrEqual(0);
        await review.locator('[data-host-apply-button]').click();
        const result = page.locator('#stack-deploy [data-host-record]');
        await expect(result.locator('[data-host-outcome]')).toHaveText('Deploy failed, rolled back');
        await expect(result).toHaveAttribute('data-level', 'wrong');
        await expect(result.getByRole('list', { name: 'Steps' })).toBeHidden();
        // The main reason is read without opening, and once when open.
        const brief = result.locator('[data-host-brief]');
        await expect(brief).toHaveText('The health check of fixture-web failed.');
        await expect(brief).toBeVisible();
        await result.locator('[id$="-line"]').press('Enter');
        await expect(brief).toBeHidden();
        await expect(result.locator('[data-host-why]')).toContainText('Data is not restored');
        // Why, what the container last wrote, and each step with its time.
        await expect(result.locator('[data-host-why]')).toContainText('The health check of fixture-web failed.');
        await expect(result.locator('pre[data-host-output]')).toContainText('schema 7 is newer than 6');
        await expect(result.getByRole('list', { name: 'Steps' }).getByRole('listitem')).toHaveText(
          [/Sent\s*0:00/, /Checked\s*0:01/, /Pulled example\/web:2\s*0:06/, /Replaced fixture-web\s*0:14/, /Fixture-web not healthy\s*1:14/, /Put fixture-web back\s*1:19/]);
        expect(await overflow(page)).toBeLessThanOrEqual(0);
        // The answer's times are relative, with the exact one on hover.
        await result.getByRole('button', { name: 'What the host said' }).click();
        await expect(result.locator('time[data-relative]').first()).toHaveText(/ago|just now|in /);
        await expect(result.locator('time[data-relative]').first()).toHaveAttribute('title', /\d/);
        // History keeps the steps, and asks for the output when the record is opened.
        await page.goto(`${base}${stackPath('homepage')}?tab=history`);
        await page.waitForLoadState('networkidle'); // htmx minds a new button only once it settled
        const record = page.locator('#stack-host-history [data-host-record]').first();
        await expect(record.getByRole('list', { name: 'Steps' })).toBeHidden();
        await expect(record).not.toContainText('schema 7');
        await record.getByRole('button', { name: /^Deploy failed, rolled back/ }).press('Enter');
        await expect(record.getByRole('list', { name: 'Steps' }).getByRole('listitem')).toHaveCount(6);
        await expect(page.locator('#stack-host-history pre[data-host-output]').first()).toContainText('schema 7 is newer than 6');
        expect(await overflow(page)).toBeLessThanOrEqual(0);
      });

      test('a refused rollback shows why and offers a review without it', async ({ page }) => {
        await open(page, 'reports');
        await page.locator('#host-plan-button').click();
        const offer = page.locator('[data-host-without-rollback]');
        await expect(page.locator('#plan-result')).toContainText('Rollback cannot be used with a lifecycle job');
        await expect(page.locator('[data-host-apply-button]')).toHaveCount(0);
        // The notice reads as one column: its title is not squeezed beside the text.
        const title = await page.locator('[data-host-notice] .ui-alert-text b').boundingBox();
        expect((await offer.boundingBox()).y).toBeGreaterThan(title.y + title.height - 1);
        expect(await overflow(page)).toBeLessThanOrEqual(0);
        // What a host says at length wraps inside the notice.
        const fits = await page.locator('[data-host-notice] .ui-alert-more').evaluate(notice => {
          const detail = notice.appendChild(document.createElement('pre'));
          detail.textContent = 'these paths in the stack folder block the deploy '.repeat(8);
          const fit = detail.scrollWidth <= detail.clientWidth;
          detail.remove();
          return fit;
        });
        expect(fits).toBe(true);
        await page.locator('[data-host-notice]').getByRole('button', { name: 'Review without rollback' }).click();
        await expect(page.locator('[data-host-review]').getByLabel(choice)).not.toBeChecked();
        await expect(page.locator('[data-host-apply-button]')).toBeVisible();
      });

      test('an interrupted update is recovered by an explicit choice', async ({ page }) => {
        await open(page, 'observability');
        const banner = page.locator('#update-interrupted');
        await expect(banner).toContainText('grafana.dill-previous');
        await expect(banner.getByRole('button', { name: 'Recover current containers' })).toBeInViewport();
        expect(await overflow(page)).toBeLessThanOrEqual(0);
        for (const [kept, verb] of [['previous', 'restore'], ['current', 'keep']]) {
          await page.getByRole('tab', { name: 'Overview', exact: true }).click();
          await banner.getByRole('button', { name: `Recover ${kept} containers` }).click();
          const review = page.locator('[data-host-review]');
          await expect(review.getByRole('button', { name: `Recover ${kept} on this host` })).toBeVisible();
          await expect(review).toContainText('grafana/grafana:11.3');
          await expect(review).toContainText('grafana/grafana:11.4');
          await expect(review).toContainText(verb);
          await expect(review.locator('[data-host-container]')).toHaveCount(2);
          await expect(review.locator('[data-host-recover-note]')).toContainText('Data is not restored.');
          expect(await overflow(page)).toBeLessThanOrEqual(0);
        }
      });
    });
  }
}
