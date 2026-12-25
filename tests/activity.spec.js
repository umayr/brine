const { test, expect } = require('@playwright/test');

const full = process.env.BRINE_ACTIVITY_FIXTURE_BASE_URL;
const off = process.env.BRINE_ACTIVITY_OFF_BASE_URL;
const unreadable = process.env.BRINE_ACTIVITY_UNREADABLE_BASE_URL;
const password = process.env.BRINE_VISUAL_PASSWORD;
test.skip(!full || !off || !unreadable, 'Activity fixtures required');

// One sign-in per fixture for the whole file: the fixtures throttle repeated logins.
const states = {};
test.beforeAll(async ({ browser }) => {
  for (const [name, base] of Object.entries({ full, off, unreadable })) {
    if (!base) continue;
    const context = await browser.newContext();
    const page = await context.newPage();
    await page.goto(new URL('/login', base).href);
    await page.getByLabel('Username').fill('admin');
    await page.getByLabel('Password').fill(password);
    await page.getByRole('button', { name: /sign in|log in/i }).click();
    await expect(page).toHaveURL(new URL('/', base).href);
    states[name] = await context.storageState();
    await context.close();
  }
});

async function open(browser, name, path, { theme = 'dark', width = 1440 } = {}) {
  const base = { full, off, unreadable }[name];
  const context = await browser.newContext({ storageState: states[name], viewport: { width, height: 900 } });
  await context.addInitScript(value => localStorage.setItem('theme', value), theme);
  const page = await context.newPage();
  await page.goto(new URL(path, base).href);
  await expect(page.locator('html')).toHaveAttribute('data-theme', theme);
  return { page, context, base };
}

const rows = page => page.locator('[data-activity-row]');
const noOverflow = async page => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);

test('lists every outcome from every source with distinct states', async ({ browser }) => {
  const { page, context } = await open(browser, 'full', '/activity');
  await expect(page.getByRole('heading', { name: 'Activity', level: 1 })).toBeVisible();
  await expect(rows(page)).toHaveCount(50);
  for (const outcome of ['succeeded', 'failed', 'unknown', 'pending', 'refused']) {
    await expect(page.locator(`[data-activity-row][data-outcome="${outcome}"]`).first()).toBeVisible();
  }
  // Webhook requests are dated now, so they head the list; sources are named per row.
  await expect(rows(page).first()).toContainText('Webhook');
  // Deploys through Brine's own agent, with Dill's outcome and who started them.
  await expect(page.locator('[data-activity-row]', { hasText: 'Stack action' }).first()).toBeVisible();
  await expect(page.locator('[data-activity-row]', { hasText: 'Stack action by webhook' })).toHaveCount(1);
  await expect(page.locator('[data-activity-row][data-outcome="succeeded"]', { hasText: 'Stack action by webhook' })).toContainText('this host');
  await expect(page.locator('[data-activity-row][data-outcome="failed"]', { hasText: 'Stack action' }).filter({ hasText: 'edge-docs' })).toHaveCount(1);
  await expect(page.getByRole('status').filter({ hasText: /Showing 1–50 of 76/ })).toBeVisible();
  // Nothing is unavailable or off in the full fixture.
  await expect(page.locator('[data-activity-unavailable], [data-activity-off]')).toHaveCount(0);
  // Relative time with the exact time on focus.
  const time = rows(page).first().locator('time[data-relative]');
  await expect(time).toHaveText(/ago|now|just/);
  await time.focus();
  await expect(rows(page).first().locator('.exact-time')).toContainText('UTC');
  await context.close();
});

test('the second page holds the older records', async ({ browser }) => {
  const { page, context } = await open(browser, 'full', '/activity?page=2');
  await expect(rows(page)).toHaveCount(26);
  await expect(page.getByRole('link', { name: 'Newer' })).toBeVisible();
  await expect(page.getByRole('link', { name: 'Older' })).toHaveCount(0);
  await context.close();
});

test('filters by outcome chip, stack, target and text', async ({ browser }) => {
  const { page, context } = await open(browser, 'full', '/activity');
  await page.getByRole('link', { name: /^Unknown/ }).click();
  await expect(page).toHaveURL(/outcome=unknown/);
  const n = await rows(page).count();
  expect(n).toBeGreaterThanOrEqual(3);
  for (const outcome of await rows(page).evaluateAll(list => list.map(r => r.dataset.outcome))) expect(outcome).toBe('unknown');
  await expect(page.getByRole('link', { name: /^Unknown/ })).toHaveAttribute('aria-pressed', 'true');

  await page.getByLabel('Stack').selectOption('media');
  await expect(page).toHaveURL(/stack=media/);
  for (const stack of await rows(page).evaluateAll(list => list.map(r => r.cells[2].textContent.trim()))) expect(stack).toBe('media');

  await page.goto(new URL('/activity', page.url()).href);
  await page.getByLabel('Target').selectOption('this host');
  await expect(page).toHaveURL(/target=this(\+|%20)host/);
  // Brine's own deploys, jobs and webhooks all go by the one name.
  await expect(rows(page)).toHaveCount(50);
  for (const target of await rows(page).evaluateAll(list => list.map(r => r.cells[3].textContent.trim()))) expect(target).toBe('this host');
  await expect(rows(page).filter({ hasText: 'Stack action by webhook' }).first()).toBeVisible();

  await page.goto(new URL('/activity', page.url()).href);
  const filter = page.locator('input[data-filter]');
  await page.keyboard.press('/');
  await expect(filter).toBeFocused();
  await page.keyboard.type('edge-sync');
  // Typing narrows the rows on this page at once; Enter searches every page.
  await expect(rows(page).locator('visible=true')).toHaveCount(1);
  await page.keyboard.press('Enter');
  await expect(page).toHaveURL(/q=edge-sync/);
  await expect(rows(page)).toHaveCount(1);
  await page.getByRole('link', { name: 'Clear filters' }).click();
  await expect(rows(page)).toHaveCount(50);
  await context.close();
});

test('j/k select rows and Enter opens the detail page', async ({ browser }) => {
  const { page, context } = await open(browser, 'full', '/activity');
  await page.keyboard.press('j');
  await expect(rows(page).nth(0)).toHaveAttribute('aria-selected', 'true');
  await page.keyboard.press('j');
  await page.keyboard.press('k');
  await expect(rows(page).nth(0)).toHaveAttribute('aria-selected', 'true');
  const href = await rows(page).nth(0).getAttribute('data-href');
  await page.keyboard.press('Enter');
  await expect(page).toHaveURL(new RegExp(href.replace(/[/]/g, '\\/') + '$'));
  await expect(page.locator('[data-activity-detail]')).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(page).toHaveURL(/\/activity$/);
  await context.close();
});

test('detail shows every recorded field and offers no recovery control', async ({ browser }) => {
  const { page, context } = await open(browser, 'full', '/activity?outcome=unknown&stack=media');
  await rows(page).filter({ hasText: 'Stack action' }).first().locator('a').first().click();
  const detail = page.locator('[data-activity-detail]');
  await expect(detail).toContainText('Unknown');
  await expect(detail.locator('[data-activity-fields]')).toContainText('Request ID');
  // No retry, replay or fence control is added here.
  await expect(detail.locator('button, form, input[type=submit]')).toHaveCount(0);
  await expect(page.getByRole('link', { name: 'All activity for this stack' })).toHaveAttribute('href', /\/activity\?stack=media/);
  await context.close();
});

test('a host deploy record shows its raw values', async ({ browser }) => {
  const { page, context } = await open(browser, 'full', '/activity?stack=homepage&outcome=failed');
  await rows(page).filter({ hasText: 'Stack action' }).first().locator('a').first().click();
  await expect(page.locator('[data-activity-fields]')).toContainText('Source revision');
  await expect(page.locator('[data-activity-fields]')).toContainText('5'.repeat(64));
  await expect(page.locator('[data-activity-fields]')).toContainText('Dill outcome');
  await context.close();
});

test('invalid and unknown IDs are 404 and never reach a source', async ({ browser }) => {
  const { page, context, base } = await open(browser, 'full', '/activity');
  for (const id of ['a-123', 'x-' + '0'.repeat(32), 'a-' + '0'.repeat(32), '%2e%2e%2fsettings']) {
    const response = await page.request.get(new URL('/activity/' + id, base).href);
    expect(response.status(), id).toBe(404);
  }
  await context.close();
});

test('host deploys off is stated, not shown as no activity', async ({ browser }) => {
  const { page, context } = await open(browser, 'off', '/activity');
  const note = page.locator('[data-activity-off="deploys"]');
  await expect(note).toContainText('Deploys off');
  await expect(page.locator('[data-activity-unavailable]')).toHaveCount(0);
  await expect(page.locator('[data-activity-empty]')).toHaveCount(0);
  await expect(rows(page).first()).toBeVisible(); // other sources still render
  await expect(page.locator('[data-activity-row]', { hasText: 'Stack action' })).toHaveCount(0);
  await context.close();
});

test('an unreadable source is listed as unavailable while the others render', async ({ browser }) => {
  const { page, context } = await open(browser, 'unreadable', '/activity');
  await expect(page.locator('[data-activity-row]', { hasText: 'Webhook' }).first()).toBeVisible();
  await expect(page.locator('[data-activity-unavailable="deploys"]')).toContainText('Some deploys unavailable');
  await expect(page.locator('[data-activity-row]', { hasText: 'Stack action' }).first()).toBeVisible(); // the other stacks'

  // A record of an unreadable source is unavailable, not missing.
  const response = await page.request.get(new URL('/activity/d-' + '1'.repeat(32), unreadable).href);
  expect(response.status()).toBe(503);
  await context.close();
});

test('reachable from the nav, the palette and the stack page', async ({ browser }) => {
  const { page, context } = await open(browser, 'full', '/stacks/media');
  await expect(page.locator('#stack-activity-link')).toHaveText('All activity for this stack');
  await page.locator('#stack-details > summary').click();
  await page.locator('#stack-activity-link').click();
  await expect(page).toHaveURL(/\/activity\?stack=media$/);
  await page.getByRole('button', { name: 'Other pages' }).or(page.locator('summary[aria-label="Other pages"]')).first().click();
  await expect(page.getByRole('navigation', { name: 'Other pages' }).getByRole('link', { name: 'Activity' })).toHaveAttribute('aria-current', 'page');
  await page.goto(new URL('/', page.url()).href);
  await page.keyboard.press('ControlOrMeta+k');
  await page.locator('#palette-input').fill('activity');
  await page.getByRole('option', { name: /Activity/ }).first().click();
  await expect(page).toHaveURL(/\/activity$/);
  await page.goto(new URL('/', page.url()).href);
  await page.keyboard.press('g');
  await page.keyboard.press('y');
  await expect(page).toHaveURL(/\/activity$/);
  await context.close();
});

for (const theme of ['dark', 'light']) {
  test(`mobile cards at 390px in the ${theme} theme`, async ({ browser }, testInfo) => {
    const { page, context } = await open(browser, 'full', '/activity', { theme, width: 390 });
    await expect(rows(page).first()).toBeVisible();
    await noOverflow(page);
    // Cards label each value.
    await expect(rows(page).first().locator('td[data-l="Outcome"]')).toBeVisible();
    await page.screenshot({ path: testInfo.outputPath(`activity-${theme}-390.png`) });
    await page.goto(new URL('/activity?outcome=unknown', page.url()).href);
    await rows(page).first().locator('a').first().click();
    await expect(page.locator('[data-activity-detail]')).toBeVisible();
    await noOverflow(page);
    await context.close();
  });

  test(`desktop list and detail in the ${theme} theme`, async ({ browser }, testInfo) => {
    const { page, context } = await open(browser, 'full', '/activity', { theme });
    await expect(rows(page).first()).toBeVisible();
    await noOverflow(page);
    await page.screenshot({ path: testInfo.outputPath(`activity-${theme}-1440.png`) });
    await context.close();
  });
}

test('the chord hint does not advertise Activity without sign-in', async ({ page }) => {
  const plain = process.env.BRINE_FIXTURE_BASE_URL;
  test.skip(!plain, 'No-auth fixture required');
  await page.goto(plain + '/stacks');
  await expect(page.locator('a[href="/activity"]')).toHaveCount(0);
  await page.keyboard.press('g');
  await expect(page.locator('#chord-hint')).toContainText('hosts');
  await expect(page.locator('#chord-hint')).not.toContainText('activity');
});

test('the lede is set apart from what follows it', async ({ browser }) => {
  const { page, context } = await open(browser, 'full', '/activity');
  await expect(page.locator('.activity-lede')).toHaveCSS('margin-bottom', '16px');
  await context.close();
});
