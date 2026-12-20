const { test, expect } = require('@playwright/test');

const ok = process.env.BRINE_VISUAL_BASE_URL;
const nearFull = process.env.BRINE_AUDIT_FULL_BASE_URL;
const down = process.env.BRINE_AUDIT_DOWN_BASE_URL;
const password = process.env.BRINE_VISUAL_PASSWORD;
test.skip(!ok || !password, 'Requires disposable authenticated fixtures');

// One sign-in per fixture: the login limiter is shared by every spec on that server.
const sessions = {};
async function open(browser, base, { width = 1440, theme = 'dark' } = {}) {
  if (!sessions[base]) {
    const first = await browser.newContext();
    const login = await first.newPage();
    await login.goto(new URL('/login?next=%2Fsettings%2Faudit', base).href);
    await login.getByLabel('Username').fill('admin');
    await login.getByLabel('Password').fill(password);
    await login.getByRole('button', { name: 'Sign in' }).click();
    await login.waitForURL('**/settings/audit');
    sessions[base] = await first.storageState();
    await first.close();
  }
  const context = await browser.newContext({ viewport: { width, height: 900 }, storageState: sessions[base] });
  await context.addInitScript(value => localStorage.setItem('theme', value), theme);
  const page = await context.newPage();
  await page.goto(new URL('/settings/audit', base).href);
  return { context, page };
}

test('audit log lists entries newest first and filters by actor, action and object', async ({ browser }) => {
  const { context, page } = await open(browser, ok);
  await expect(page.getByRole('heading', { name: 'Audit log', level: 2 })).toBeVisible();
  const nav = page.getByRole('navigation', { name: 'Settings sections' });
  await expect(nav.getByRole('link', { name: 'Audit log' })).toHaveAttribute('aria-current', 'page');
  const rows = page.locator('#audit-body tr[data-row]');
  await expect(rows).toHaveCount(9);
  await expect(rows.first()).toContainText('container.stop');
  await expect(rows.first().locator('time[data-relative]')).toBeVisible();
  await expect(rows.last()).toContainText('stack.deploy');
  // Host and stack have their own columns, a deploy's revision sits under its
  // stack, and an option is a tag beside the action.
  await expect(rows.first().locator('td[data-l="Host"]')).toHaveText('edge-1');
  // A host name never breaks at its hyphen.
  expect(await rows.first().locator('td[data-l="Host"] bdi').evaluate(el => el.getClientRects().length)).toBe(1);
  await expect(rows.first().locator('td[data-l="Action"] .ui-badge')).toHaveText('emergency');
  await expect(rows.last().locator('td[data-l="Stack"]')).toContainText('homepage');
  await expect(rows.last().locator('td[data-l="Stack"] .ui-cell-sub')).toHaveText('9f2c4e7a1b3d');
  const filter = page.locator('input[data-filter]');
  await filter.fill('ci');
  await expect(page.locator('#audit-body tr[data-row]:not([hidden])')).toHaveCount(3);
  await filter.fill('edge-1');
  await expect(page.locator('#audit-body tr[data-row]:not([hidden])')).toHaveCount(2);
  await filter.fill('homepage');
  await expect(page.locator('#audit-body tr[data-row]:not([hidden])')).toHaveCount(2);
  await filter.fill('nothing-matches');
  await expect(page.locator('#audit-none')).toBeVisible();
  await filter.fill('');
  await expect(page.locator('#audit-none')).toBeHidden();
  // Refusals and errors are labelled distinctly from accepted requests.
  await expect(page.locator('.ui-badge', { hasText: 'Refused' }).first()).toBeVisible();
  await expect(page.locator('.ui-badge', { hasText: 'Error' }).first()).toBeVisible();
  await context.close();
});

test('audit log is keyboard operable and offers a JSONL export', async ({ browser }) => {
  const { context, page } = await open(browser, ok);
  await page.keyboard.press('/');
  await expect(page.locator('input[data-filter]')).toBeFocused();
  await page.keyboard.type('stack.restart');
  await expect(page.locator('#audit-body tr[data-row]:not([hidden])')).toHaveCount(1);
  await page.keyboard.press('Escape');
  const download = page.waitForEvent('download');
  await page.getByRole('link', { name: 'Export' }).click();
  const file = await download;
  expect(file.suggestedFilename()).toBe('brine-audit.jsonl');
  const text = await require('node:fs/promises').readFile(await file.path(), 'utf8');
  const lines = text.trim().split('\n').map(line => JSON.parse(line));
  expect(lines).toHaveLength(8);
  expect(Object.keys(lines[0]).sort()).toEqual(expect.arrayContaining(['action', 'actor', 'result', 'status', 'time']));
  // The palette lists the page.
  await page.keyboard.press('ControlOrMeta+k');
  await page.keyboard.type('Audit');
  await expect(page.getByRole('dialog').getByText('Audit log').first()).toBeVisible();
  await context.close();
});

for (const theme of ['light', 'dark']) {
  for (const width of [1440, 390]) {
    test(`audit log fits at ${width}px in ${theme} mode`, async ({ browser }, info) => {
      const { context, page } = await open(browser, ok, { width, theme });
      await expect(page.locator('html')).toHaveAttribute('data-theme', theme);
      await expect(page.locator('#audit-body tr[data-row]').first()).toBeVisible();
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBeTruthy();
      if (width === 390) {
        // Cards: every cell carries its label.
        await expect(page.locator('#audit-body tr').first().locator('td[data-l="Actor"]')).toBeVisible();
      }
      await page.screenshot({ path: info.outputPath(`audit-${theme}-${width}.png`), fullPage: true });
      await context.close();
    });
  }
}

test('near-full log warns on the page and in the attention queue, and rows stay visible', async ({ browser }) => {
  test.skip(!nearFull, 'near-full fixture not configured');
  const { context, page } = await open(browser, nearFull);
  const notice = page.getByRole('status').filter({ hasText: 'Audit log nearly full' });
  await expect(notice).toBeVisible();
  await expect(page.locator('#audit-body tr[data-row]').first()).toBeVisible();
  await page.goto(new URL('/attention', nearFull).href);
  await expect(page.getByText('Nearly full')).toBeVisible();
  await context.close();
});

test('unreadable log is unavailable, never empty, and raises attention', async ({ browser }) => {
  test.skip(!down, 'unavailable fixture not configured');
  for (const width of [1440, 390]) {
    const { context, page } = await open(browser, down, { width });
    await expect(page.getByRole('alert')).toContainText('Audit log unavailable');
    await expect(page.getByText('No requests have been recorded')).toHaveCount(0);
    await expect(page.locator('table')).toHaveCount(0);
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBeTruthy();
    const response = await page.request.get(new URL('/settings/audit/export', down).href);
    expect(response.status()).toBe(503);
    await page.goto(new URL('/attention', down).href);
    await expect(page.getByText('Unavailable').first()).toBeVisible();
    await context.close();
  }
});

test('unauthenticated visitors cannot read or export the audit log', async ({ request }) => {
  for (const path of ['/settings/audit', '/settings/audit/export']) {
    const response = await request.get(new URL(path, ok).href, { maxRedirects: 0 });
    expect([301, 302, 303, 401, 403]).toContain(response.status());
  }
});
