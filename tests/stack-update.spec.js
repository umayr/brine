const { test, expect } = require('@playwright/test');

// A stack on this machine, on the signed-in fixture whose synthetic agent
// answers an update's two plans and its pull. Nothing is fetched or applied.
const base = process.env.BRINE_UPDATE_BASE_URL;
const image = 'registry.example.com/synthetic/dashboard:stable';
const overflow = page => page.evaluate(() => document.documentElement.scrollWidth - innerWidth);

async function open(page) {
  await page.goto(`${base}/login?next=%2Fstacks%2Fhomepage`);
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL('**/stacks/homepage');
}

for (const theme of ['dark', 'light']) {
  for (const width of [390, 1440]) {
    test(`Update pulls, then shows the image change to review (${theme}, ${width}px)`, async ({ page }) => {
      await page.setViewportSize({ width, height: 900 });
      await page.addInitScript(value => localStorage.setItem('theme', value), theme);
      await open(page);
      const update = page.getByRole('group', { name: 'Stack actions' }).getByRole('button', { name: 'Update', exact: true });
      await expect(update).toBeInViewport();
      await update.click();
      await expect(page.getByRole('tab', { name: 'Plan', exact: true })).toHaveAttribute('aria-selected', 'true');
      const step = page.locator('[data-host-update]');
      await expect(step.locator('[data-host-update-images]')).toHaveText(image);
      await expect(step).toContainText('Pulled images stay on the host even if you cancel.');
      await expect(step.getByLabel('Registry username')).toBeVisible();
      await expect(step.getByLabel('Registry password or token')).toBeVisible();
      await expect(page.locator('[data-host-apply-button]')).toHaveCount(0);
      expect(await overflow(page)).toBeLessThanOrEqual(0);
      await step.getByRole('button', { name: 'Pull images' }).click();
      const review = page.locator('[data-host-review]');
      await expect(review).toContainText('1f0c9a7b44de');
      await expect(review).toContainText('9be2d1c03a5f');
      await expect(review.locator('[data-host-update-note]')).toHaveText('Pulled images stay on the host even if you cancel.');
      await expect(review.getByRole('button', { name: 'Update on this host' })).toBeVisible();
      expect(await overflow(page)).toBeLessThanOrEqual(0);
    });
  }
}

test('a failed pull shows why and offers nothing to apply', async ({ page }) => {
  await page.route('**/host/update-pull', route => route.fulfill({ headers: { 'Content-Type': 'text/plain', 'X-Brine-Page-Part': 'synthetic' }, body: `Pulling 1 of 1: ${image}\n[brine] html\n<i>said by the host</i>\nsynthetic\n<div role="alert">Update stopped</div>` }));
  await open(page);
  await page.getByRole('button', { name: 'Update', exact: true }).click();
  await page.getByRole('button', { name: 'Pull images' }).click();
  await expect(page.locator('#plan-result')).toHaveText('Update stopped');
});

test('Cancel before pulling pulls nothing', async ({ page }) => {
  let pulls = 0;
  page.on('request', request => { if (request.url().includes('/host/update-pull')) pulls++; });
  await open(page);
  await page.getByRole('button', { name: 'Update', exact: true }).click();
  await page.locator('[data-host-update]').getByRole('button', { name: 'Cancel' }).click();
  await expect(page.locator('#plan-result')).toContainText('Nothing was pulled or recreated.');
  expect(pulls).toBe(0);
});

// A workspace stack has no Git settings, so the rollback setting of its
// automatic deploys has its own section. The fixture is read-only, so the save
// is answered here.
for (const theme of ['dark', 'light']) {
  test(`the owner saves the automatic-deploy rollback setting (${theme}, 390px)`, async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await page.addInitScript(value => localStorage.setItem('theme', value), theme);
    const posts = [];
    await page.route('**/web/stacks/homepage/auto-rollback', route => {
      posts.push([route.request().method(), route.request().postData() || '', !!route.request().headers()['x-csrf-token']]);
      return route.fulfill({ contentType: 'text/html', body: '<div>Automatic deploy setting saved</div>' });
    });
    await open(page);
    await page.getByRole('tab', { name: 'Compose' }).click();
    const section = page.locator('details.stack-settings', { hasText: 'Automatic deploys' });
    await section.locator('summary').click();
    const box = section.getByRole('checkbox', { name: 'Put the old containers back if an automatic deploy fails' });
    const save = section.getByRole('button', { name: 'Save rollback setting' });
    for (const on of [true, false]) {
      await box.setChecked(on);
      await save.click();
      await expect.poll(() => posts.length).toBe(on ? 1 : 2);
      await expect(section.getByRole('status')).toHaveText('Automatic deploy setting saved');
    }
    expect(posts).toEqual([['POST', 'auto_rollback=on', true], ['POST', '', true]]);
    expect(await overflow(page)).toBeLessThanOrEqual(0);
    await section.screenshot({ path: test.info().outputPath(`auto-rollback-${theme}.png`) });
  });
}

test('teardown deletes data only once ticked, naming each volume', async ({ page }) => {
  const errors = [];
  page.on('pageerror', err => errors.push(err.message));
  await open(page);
  await page.locator('#host-teardown-button').click();
  const review = page.locator('[data-host-review]');
  const choice = review.getByRole('checkbox', { name: "Also delete this stack's data" });
  await expect(choice).not.toBeChecked();
  await expect(review.locator('[data-host-delete-warning]')).toHaveCount(0);
  await choice.check();
  await expect(review.locator('[data-host-delete-warning]')).toContainText('homepage_data. This cannot be undone.');
  await expect(review.getByRole('button', { name: /Teardown and delete data on/ })).toBeVisible();
  await expect(review.getByLabel(/to confirm/)).toBeVisible();
  await choice.uncheck();
  await expect(review.locator('[data-host-delete-warning]')).toHaveCount(0);
  expect(errors).toEqual([]);
});

test('unticking delete data stops the review on screen from being sent', async ({ page }) => {
  await open(page);
  await page.locator('#host-teardown-button').click();
  const review = page.locator('[data-host-review]');
  const choice = review.getByRole('checkbox', { name: "Also delete this stack's data" });
  await choice.check();
  const send = review.getByRole('button', { name: /Teardown and delete data on/ });
  await expect(send).toBeEnabled();
  const old = await send.elementHandle();
  // The new plan never comes.
  await page.route('**/web/stacks/homepage/host/plan', () => {});
  // A click, not uncheck(): the box goes away with the review.
  await choice.click();
  expect(await old.evaluate(button => button.disabled)).toBe(true);
});

// A change with nothing beside its name, such as a removal or the pull of a
// digest-pinned image, has the width of the review.
test('a change that is only a name is not wrapped into the first column', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 });
  await open(page);
  await page.getByRole('group', { name: 'Stack actions' }).getByRole('button', { name: 'Teardown', exact: true }).click();
  const change = page.locator('[data-host-review] .ui-diff-svc').filter({ hasText: 'homepage-web' });
  const width = async locator => (await locator.boundingBox()).width;
  expect(await width(change.locator('.ui-diff-head'))).toBeGreaterThan(await width(change) / 2);
});
