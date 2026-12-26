const { test, expect } = require('@playwright/test');
const base = process.env.BRINE_FIXTURE_BASE_URL;

for (const source of ['local', 'git']) {
  for (const failure of ['network', 'http']) {
    test(`${source} creation reports unconfirmed ${failure} outcome`, async ({ page }, testInfo) => {
      await page.setViewportSize({ width: 390, height: 850 });
      let requests = 0;
      await page.route(source === 'local' ? '**/web/stacks' : '**/web/stacks/git', route => {
        requests++;
        return failure === 'network' ? route.abort() : route.fulfill({ status: 503 });
      });
      await page.goto(new URL('/stacks/new', base).href);
      await page.getByRole('button', { name: source === 'local' ? 'Write Pkl' : 'Clone Git' }).click();
      if (source === 'git') await page.getByLabel('Address').fill('https://example.invalid/project.git');
      await page.locator(source === 'local' ? '#local-stack-name' : '#git-stack-name').fill('fixture-stack');
      const submit = page.getByRole('button', { name: 'Create and plan' });
      await submit.focus(); await page.keyboard.press('Enter');
      const result = page.locator(source === 'local' ? '#local-result' : '#git-result');
      await expect(result).toContainText('Creation could not be confirmed');
      await expect(result).toContainText('partial files before retrying');
      await expect(result).toHaveAttribute('role', 'status');
      expect(requests).toBe(1);
      await page.screenshot({ path: testInfo.outputPath('creation-uncertain.png') });
    });
  }
}

test('one way in is open at a time, keeps its draft, and one creation blocks the other', async ({ page }) => {
  let release, started, requests = 0;
  const held = new Promise(resolve => { release = resolve; });
  const begun = new Promise(resolve => { started = resolve; });
  await page.route('**/web/stacks', async route => { requests++; started(); await held; await route.fulfill({ status: 200, body: 'Synthetic validation result' }); });
  await page.goto(new URL('/stacks/new', base).href);
  const pkl = page.getByRole('button', { name: 'Write Pkl' });
  const git = page.getByRole('button', { name: 'Clone Git' });
  const create = page.getByRole('button', { name: 'Create and plan' });
  await expect(pkl).toHaveAttribute('aria-expanded', 'false');
  await pkl.click();
  await expect(pkl).toHaveAttribute('aria-expanded', 'true');
  await page.locator('#local-stack-name').fill('fixture-stack');
  await create.click(); await begun;
  await expect(page.locator('#local-result')).toContainText('Creating stack');
  await git.focus(); await page.keyboard.press('Enter');
  await expect(git).toHaveAttribute('aria-expanded', 'true');
  await expect(pkl).toHaveAttribute('aria-expanded', 'false');
  await expect(create).toBeDisabled();
  release();
  await expect(create).toBeEnabled();
  expect(requests).toBe(1);
  await expect(page.getByLabel('Auto-deploy')).toBeHidden();
  await page.getByRole('button', { name: 'Branch, folder, auto-deploy' }).press('Enter');
  await expect(page.locator('#poll-row')).toBeHidden();
  await page.getByLabel('Auto-deploy').check();
  await expect(page.locator('#poll-row')).toBeVisible();
  await pkl.click();
  await expect(page.locator('#local-stack-name')).toHaveValue('fixture-stack');
  await expect(page.getByRole('button', { name: 'Add file' })).toBeVisible();
});
