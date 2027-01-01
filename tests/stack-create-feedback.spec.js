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
      await page.locator(`[data-way="${source === 'local' ? 'pkl' : 'git'}"]`).click();
      if (source === 'git') await page.getByLabel('Address').fill('https://example.invalid/project.git');
      await page.locator(source === 'local' ? '#local-stack-name' : '#git-stack-name').fill('fixture-stack');
      const submit = page.locator('[data-create-submit]:visible');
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
  const pkl = page.locator('[data-way="pkl"]');
  const git = page.locator('[data-way="git"]');
  const create = page.locator('[data-create-submit]:visible');
  await expect(pkl).toHaveAttribute('aria-selected', 'false');
  await pkl.click();
  await expect(pkl).toHaveAttribute('aria-selected', 'true');
  await page.locator('#local-stack-name').fill('fixture-stack');
  await create.click(); await begun;
  await expect(page.locator('#local-result')).toContainText('Creating stack');
  await git.focus(); await page.keyboard.press('Enter');
  await expect(git).toHaveAttribute('aria-selected', 'true');
  await expect(pkl).toHaveAttribute('aria-selected', 'false');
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

test('the ways to make a stack are tabs, by keyboard and by address', async ({ page }) => {
  await page.goto(new URL('/stacks/new', base).href);
  const way = name => page.locator(`[data-way="${name}"]`);
  await expect(page.locator('#new-apps')).toBeVisible();
  await way('catalog').press('ArrowRight');
  await expect(way('compose')).toBeFocused();
  await expect(page.locator('#new-compose')).toBeVisible();
  await expect(page.locator('#new-apps')).toBeHidden();
  await expect(page).toHaveURL(/source=compose$/);
  await page.keyboard.press('ArrowLeft');
  await expect(page).toHaveURL(/\/stacks\/new$/);
  await page.goto(new URL('/stacks/new?source=pkl', base).href);
  await expect(way('pkl')).toHaveAttribute('aria-selected', 'true');
  await expect(page.locator('#new-pkl .cm-editor')).toBeVisible();
  await page.goto(new URL('/stacks/new?source=nothing', base).href);
  await expect(way('catalog')).toHaveAttribute('aria-selected', 'true');
});
