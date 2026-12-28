const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');
const base = process.env.BRINE_FIXTURE_BASE_URL;
const authBase = process.env.BRINE_VISUAL_BASE_URL;
const password = process.env.BRINE_VISUAL_PASSWORD;

for (const width of [390, 1440]) {
  test(`stack Delete is quiet, in sight and separated from Teardown at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    await page.goto(new URL(stackPath('homepage'), base).href);
    const actions = page.getByRole('group', { name: 'Stack actions' });
    const phone = width <= 680;
    if (phone) await actions.getByRole('button', { name: 'More' }).click();
    const within = phone ? page.locator('#actions-sheet') : actions;
    const teardown = within.getByRole('button', { name: 'Teardown' });
    const del = within.getByRole('button', { name: 'Delete' });
    await expect(teardown).toBeInViewport();
    await expect(del).toBeInViewport();
    const style = (button, name) => button.evaluate((el, name) => getComputedStyle(el)[name], name);
    const plan = actions.locator('#host-plan-button');
    expect(await style(del, 'backgroundColor'), 'Delete is not filled like Plan').not.toBe(await style(plan, 'backgroundColor'));
    expect(await style(del, 'color'), 'Both are written alike').toBe(await style(teardown, 'color'));
    if (phone) {
      // In the sheet a line sets what removes apart, and Delete is under Teardown.
      const [t, r, d] = await Promise.all([teardown.boundingBox(), within.locator('[data-sheet-actions] > hr').boundingBox(), del.boundingBox()]);
      expect(r.y).toBeLessThan(t.y);
      expect(d.y).toBeGreaterThanOrEqual(t.y + t.height);
      return;
    }
    const restart = actions.locator('#host-restart-button');
    expect(await style(del, 'color'), 'Delete is quieter than Restart').not.toBe(await style(restart, 'color'));
    // What removes stands apart at the far end, and Delete apart from Teardown.
    const [t, r, d] = await Promise.all([teardown.boundingBox(), actions.locator('#host-restart-button').boundingBox(), del.boundingBox()]);
    expect(t.x - (r.x + r.width)).toBeGreaterThan(100);
    expect(d.x - (t.x + t.width)).toBeGreaterThanOrEqual(4);
  });
}

test('Git working tree shows a concise state with the raw detail in a disclosure', async ({ page }) => {
  await page.goto(new URL(`${stackPath('media')}?tab=compose`, base).href);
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

test('the settings menu opens on phones without clipping', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(new URL('/settings', base).href);
  await page.getByRole('button', { name: 'Settings', exact: true }).click();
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
  await page.getByRole('button', { name: 'Options' }).click();
  for (const name of ['Reload', 'Clear']) {
    const box = await page.getByRole('button', { name, exact: true }).boundingBox();
    expect(box.width).toBeGreaterThanOrEqual(24);
    expect(box.height).toBeGreaterThanOrEqual(24);
  }
  await page.goto(new URL(`${stackPath('homepage')}?tab=compose`, base).href);
  const box = await page.locator('#panel-Compose').getByRole('link', { name: 'edit' }).boundingBox();
  expect(box.width).toBeGreaterThanOrEqual(24);
  expect(box.height).toBeGreaterThanOrEqual(24);
});

test('stack editor, new stack and snippets pages have a level-one heading', async ({ page }) => {
  for (const [route, name] of [['/stacks/new', 'New stack'], [`${stackPath('homepage')}/edit`, 'homepage'], ['/recipes', 'Building blocks']]) {
    await page.goto(new URL(route, base).href);
    await expect(page.getByRole('heading', { level: 1 })).toHaveText(name);
  }
});

test.describe('authenticated shell', () => {
  test.skip(!authBase || !password, 'Requires a disposable authenticated fixture');
  for (const width of [390, 1440]) {
    test(`Sign out is in the menu of the name at ${width}px`, async ({ page }) => {
      await page.setViewportSize({ width, height: 900 });
      await page.goto(new URL('/login', authBase).href);
      await page.locator('input[name="user"]').fill('admin');
      await page.locator('input[name="password"]').fill(password);
      await page.locator('form').first().evaluate(form => form.submit());
      await page.waitForURL(url => url.pathname === '/');
      if (width <= 680) {
        // A phone's Sign out is behind More, with whose session it ends.
        await page.getByRole('button', { name: 'More', exact: true }).click();
        const sheet = page.getByRole('dialog', { name: 'More pages' });
        await expect(sheet.getByRole('button', { name: 'Sign out', exact: true })).toBeInViewport();
        await expect(sheet).toContainText('Signed in as admin');
        return;
      }
      const out = page.getByRole('button', { name: 'Sign out' });
      await expect(out).toBeHidden();
      await page.getByRole('button', { name: 'Account admin' }).press('Enter');
      await expect(out).toBeInViewport();
      await page.mouse.click(600, 600);
      await expect(out).toBeHidden();
    });
  }
});
