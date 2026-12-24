const { test, expect } = require('@playwright/test');

const baseURL = process.env.BRINE_FIXTURE_BASE_URL;
test.skip(!baseURL, 'Read-only fixture required');
const url = route => new URL(route, baseURL).href;
const noOverflow = page => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth);

test('Live Updates shows the interval only while auto-refresh is on and keeps the 5s default', async ({ page }) => {
  await page.goto(url('/settings/live-updates'));
  const auto = page.getByRole('checkbox', { name: 'Auto-refresh' });
  const interval = page.getByLabel('Refresh interval');
  await expect(auto).toBeChecked();
  await expect(interval).toBeVisible();
  await expect(interval).toHaveValue('5');
  await auto.uncheck();
  await expect(interval).toBeHidden();
  expect(await page.evaluate(() => JSON.parse(localStorage.getItem('brine-live-updates')))).toEqual({ enabled: false, interval: 5 });
  await page.reload();
  await expect(auto).not.toBeChecked();
  await expect(interval).toBeHidden();
  await auto.check();
  await expect(interval).toBeVisible();
  await interval.selectOption('30');
  await page.reload();
  await expect(interval).toHaveValue('30');
});

test('Live Updates switch is keyboard operable', async ({ page }) => {
  await page.goto(url('/settings/live-updates'));
  const auto = page.getByRole('checkbox', { name: 'Auto-refresh' });
  await auto.focus();
  await page.keyboard.press('Space');
  await expect(auto).not.toBeChecked();
  await expect(page.locator('#interval-row')).toBeHidden();
  await page.keyboard.press('Space');
  await expect(page.locator('#interval-row')).toBeVisible();
});

test('Appearance theme and density are segmented controls with pressed state', async ({ page }) => {
  await page.goto(url('/settings'));
  const theme = page.getByRole('group', { name: 'Theme' });
  await expect(theme.getByRole('button')).toHaveText(['System', 'Light', 'Dark']);
  await theme.getByRole('button', { name: 'Dark' }).click();
  await expect(theme.getByRole('button', { name: 'Dark' })).toHaveAttribute('aria-pressed', 'true');
  await expect(theme.getByRole('button', { name: 'System' })).toHaveAttribute('aria-pressed', 'false');
  await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark');
  await expect(page.getByRole('group', { name: 'Density' }).getByRole('button', { name: 'Comfortable' })).toHaveAttribute('aria-pressed', 'true');
});

test('New stack switches between Local and Git creation without losing either draft', async ({ page }) => {
  await page.goto(url('/stacks/new'));
  await expect(page.getByRole('heading', { name: 'New stack', level: 1 })).toBeVisible();
  await expect(page.getByRole('navigation', { name: 'Breadcrumb' })).toContainText('Stacks');
  const mode = page.getByRole('group', { name: 'Start from' });
  const local = mode.getByRole('button', { name: 'Local', exact: true });
  const git = mode.getByRole('button', { name: 'Git', exact: true });
  await expect(local).toHaveAttribute('aria-pressed', 'true');
  await expect(page.locator('#form-local')).toBeVisible();
  await expect(page.locator('#form-git')).toBeHidden();
  await page.locator('#local-stack-name').fill('keep-me');
  await git.focus();
  await page.keyboard.press('Enter');
  await expect(git).toHaveAttribute('aria-pressed', 'true');
  await expect(local).toHaveAttribute('aria-pressed', 'false');
  await expect(page.locator('#form-git')).toBeVisible();
  await expect(page.locator('#form-local')).toBeHidden();
  await expect(page.getByLabel('Auto-deploy')).not.toBeChecked();
  await expect(page.locator('#poll-row')).toBeHidden();
  await page.getByLabel('Auto-deploy').check();
  await expect(page.locator('#poll-row')).toBeVisible();
  await local.click();
  await expect(page.locator('#local-stack-name')).toHaveValue('keep-me');
});

test('Building blocks and Networks & volumes filter their rows', async ({ page }) => {
  await page.goto(url('/recipes'));
  const filter = page.getByRole('searchbox', { name: 'Filter building blocks' });
  const rows = page.locator('#recipes-body [data-row]');
  const total = await rows.count();
  expect(total).toBeGreaterThan(1);
  await filter.fill('redis');
  await expect(rows.filter({ visible: true })).toHaveCount(1);
  await filter.fill('no-such-snippet');
  await expect(page.locator('#recipes-none')).toBeVisible();
  await filter.fill('');
  await expect(rows.filter({ visible: true })).toHaveCount(total);

  await page.goto(url('/resources'));
  await page.getByRole('searchbox', { name: 'Filter networks and volumes' }).fill('fixture-unused');
  await expect(page.locator('#resources-tables [data-row]').filter({ visible: true })).toHaveCount(1);
});

for (const [name, route] of [['appearance', '/settings'], ['live updates', '/settings/live-updates'], ['general', '/settings/general'], ['secrets', '/settings/secrets'], ['source history', '/settings/source-history'], ['variables', '/variables'], ['new stack', '/stacks/new'], ['editor', '/stacks/homepage/edit'], ['snippets', '/recipes'], ['new snippet', '/recipes/new'], ['resources', '/resources']]) {
  test(`${name} fits a 390px screen in both themes`, async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    for (const theme of ['light', 'dark']) {
      await page.addInitScript(value => localStorage.setItem('theme', value), theme);
      await page.goto(url(route));
      await expect(page.locator('html')).toHaveAttribute('data-theme', theme);
      await expect(page.locator('main')).toBeVisible();
      expect(await noOverflow(page), `${name} ${theme} horizontal overflow`).toBe(true);
    }
  });
}

test('settings rows keep label and control reachable on mobile', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(url('/settings'));
  for (const label of ['Theme', 'Density']) {
    const group = page.getByRole('group', { name: label });
    const box = await group.boundingBox();
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(390);
  }
  const links = page.getByRole('navigation', { name: 'Settings sections' }).getByRole('link');
  await expect(links).toHaveCount(0);
  const toggle = page.getByRole('button', { name: 'Settings: Appearance' });
  await toggle.focus();
  await page.keyboard.press('Enter');
  await expect(links).toHaveCount(18);
  await page.keyboard.press('Tab');
  await expect(links.first()).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(toggle).toBeFocused();
  await expect(links).toHaveCount(0);
});
