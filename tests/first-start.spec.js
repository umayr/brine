const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

// A signed-in Brine without stacks, beside three Compose projects of another tool.
const base = process.env.BRINE_FIRST_BASE_URL;
const down = process.env.BRINE_DOWN_FIXTURE_BASE_URL;
const variants = [['light', 1440], ['dark', 390], ['dark', 1440], ['light', 390]];
const fits = page => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth);

// One sign-in for the file: the server limits them.
let cookies;
async function open(page, path) {
  if (cookies) {
    await page.context().addCookies(cookies);
    await page.goto(base + path);
    return;
  }
  await page.goto(`${base}/login?next=${encodeURIComponent(path)}`);
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL(url => url.pathname === path);
  cookies = await page.context().cookies();
}

test.describe.configure({ mode: 'serial' });

for (const [theme, width] of variants) {
  test(`a Brine without stacks asks what to run (${theme}, ${width}px)`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    await page.addInitScript(value => localStorage.setItem('theme', value), theme);
    await open(page, '/');
    await expect(page.getByRole('heading', { level: 1 })).toHaveText('What do you want to run?');
    await expect(page.getByRole('group', { name: 'Apps' }).getByRole('button', { name: /^Jellyfin/ })).toBeVisible();
    expect(await fits(page)).toBe(true);
    await page.getByRole('button', { name: 'Bring in 3 running' }).press('Enter');
    const what = page.getByRole('region', { name: 'Bring in what runs' });
    await expect(what.getByRole('checkbox', { checked: true })).toHaveCount(3);
    for (const app of ['blog', 'lab', 'shop']) await what.getByRole('checkbox', { name: app }).press('Space');
    await expect(what.getByRole('button', { name: 'Review 0' })).toBeDisabled();
    await what.getByRole('checkbox', { name: 'shop' }).press('Space');
    expect(await fits(page)).toBe(true);
    await what.getByRole('button', { name: 'Review 1' }).press('Enter');
    await expect(page.getByRole('heading', { level: 1 })).toHaveText('Bring in shop');
  });
}

test('an app is made and planned from the first page', async ({ page }) => {
  await open(page, '/');
  await page.getByRole('button', { name: /^Uptime Kuma/ }).press('Enter');
  const planned = page.waitForRequest(request => request.method() === 'POST' && /\/plan$/.test(new URL(request.url()).pathname));
  await page.locator('[data-create-submit]:visible').press('Enter');
  await planned;
  // The address holds nothing that a reload would do again.
  await expect(page).toHaveURL(`${base}${stackPath('uptime-kuma')}?tab=plan`);
  await page.goto(`${base}/`);
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('1 stopped');
});

test('an address asks for no plan by itself', async ({ page }) => {
  await open(page, '/');
  const posts = [];
  page.on('request', request => { if (request.method() === 'POST') posts.push(request.url()); });
  await page.goto(`${base}${stackPath('uptime-kuma')}?plan=1`);
  await expect(page.getByRole('heading', { level: 1 })).toContainText('uptime-kuma');
  await page.waitForLoadState('networkidle');
  expect(posts.filter(url => url.includes('plan'))).toEqual([]);
});

for (const [theme, width] of variants) {
  test(`no engine says what to do, open on the first page and closed on New stack (${theme}, ${width}px)`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    await page.emulateMedia({ colorScheme: theme });
    await page.goto(new URL('/stacks/new', down).href);
    const notice = page.getByRole('alert').filter({ hasText: 'not reachable' });
    const why = notice.getByRole('button', { name: /not reachable/ });
    await expect(why).toHaveAttribute('aria-expanded', 'false');
    await expect(notice.getByRole('link', { name: 'Try again' })).toHaveAttribute('href', '/stacks/new');
    await why.press('Enter');
    await expect(notice.locator('#engine-help')).toBeVisible();
    expect(await fits(page)).toBe(true);
    await expect(page.getByRole('group', { name: 'Apps' })).toBeVisible();
  });
}
