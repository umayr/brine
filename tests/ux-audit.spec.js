const { test, expect } = require('@playwright/test');
const base = process.env.BRINE_FIXTURE_BASE_URL;
const authBase = process.env.BRINE_VISUAL_BASE_URL;
const password = process.env.BRINE_VISUAL_PASSWORD;

for (const width of [390, 1440]) {
  test(`stack Delete is an outlined danger action separated from Teardown at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    await page.goto(new URL('/stacks/homepage', base).href);
    const actions = page.getByRole('group', { name: 'Stack actions' });
    const teardown = actions.getByRole('button', { name: 'Teardown' });
    const del = actions.getByRole('button', { name: 'Delete' });
    await expect(teardown).toBeInViewport();
    await expect(del).toBeInViewport();
    await expect(del).toHaveClass(/ui-button-outline/);
    await expect(del).toHaveClass(/ui-button-danger/);
    const deploy = await actions.getByRole('button', { name: 'Deploy' }).evaluate(el => getComputedStyle(el).backgroundColor);
    expect(await del.evaluate(el => getComputedStyle(el).backgroundColor), 'Delete is not filled like Deploy').not.toBe(deploy);
    const rule = actions.locator('.desk-danger-rule');
    await expect(rule).toBeVisible();
    const [t, r, d] = await Promise.all([teardown.boundingBox(), rule.boundingBox(), del.boundingBox()]);
    expect(r.x).toBeGreaterThanOrEqual(t.x + t.width);
    expect(d.x).toBeGreaterThan(r.x);
  });
}

test('Git working tree shows a concise state with the raw detail in a disclosure', async ({ page }) => {
  await page.goto(new URL('/stacks/media', base).href);
  const state = page.locator('[data-git-state]');
  await expect(state).toHaveText(/^(Clean|Uncommitted changes|Unavailable)$/);
  if (await state.textContent() === 'Unavailable') {
    const detail = page.locator('details.git-state-detail');
    await expect(detail.locator('pre')).toBeHidden();
    await detail.locator('summary').click();
    await expect(detail.locator('pre')).toBeVisible();
    await expect(detail.locator('pre')).not.toBeEmpty();
  }
});

test('settings tabs wrap onto full rows on phones without clipping', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(new URL('/settings', base).href);
  const nav = page.getByRole('navigation', { name: 'Settings sections' });
  for (const link of await nav.getByRole('link').all()) {
    const box = await link.boundingBox();
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width, `${await link.textContent()} is clipped`).toBeLessThanOrEqual(390);
    expect(await link.evaluate(el => el.getClientRects().length), 'tab label must not wrap').toBe(1);
  }
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
});

test('container console controls and stack Compose edit link have 24px touch targets', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(new URL('/containers/grafana', base).href);
  for (const name of ['reload', 'clear']) {
    const box = await page.getByRole('button', { name, exact: true }).boundingBox();
    expect(box.width).toBeGreaterThanOrEqual(24);
    expect(box.height).toBeGreaterThanOrEqual(24);
  }
  await page.goto(new URL('/stacks/homepage', base).href);
  const box = await page.locator('#panel-Compose').getByRole('link', { name: 'edit' }).boundingBox();
  expect(box.width).toBeGreaterThanOrEqual(24);
  expect(box.height).toBeGreaterThanOrEqual(24);
});

test('stack editor, new stack and snippets pages have a level-one heading', async ({ page }) => {
  for (const [route, name] of [['/stacks/new', 'New stack'], ['/stacks/homepage/edit', 'homepage'], ['/recipes', 'Snippets']]) {
    await page.goto(new URL(route, base).href);
    await expect(page.getByRole('heading', { level: 1 })).toHaveText(name);
  }
});

test('dashboard observations use relative times with the exact time on focus', async ({ page }) => {
  await page.goto(new URL('/', base).href);
  const stamp = page.getByRole('region', { name: 'Last observed' }).locator('time[data-relative]').first();
  await expect(stamp).toHaveText(/ago|in |just now/);
  await expect(stamp).toHaveAttribute('title', /UTC/);
  await stamp.focus();
  await expect(stamp.locator('+ .exact-time')).toBeVisible();
});

test.describe('authenticated shell', () => {
  test.skip(!authBase || !password, 'Requires a disposable authenticated fixture');
  for (const width of [390, 1440]) {
    test(`sign-out button says Sign out at ${width}px`, async ({ page }) => {
      await page.setViewportSize({ width, height: 900 });
      await page.goto(new URL('/login', authBase).href);
      await page.locator('input[name="user"]').fill('admin');
      await page.locator('input[name="password"]').fill(password);
      await page.locator('form').first().evaluate(form => form.submit());
      await page.waitForURL(url => url.pathname === '/');
      const button = page.getByRole('button', { name: 'Sign out admin' });
      await expect(button).toBeInViewport();
      await expect(button).toContainText('Sign out');
      await expect(button).toContainText('admin');
    });
  }
});
