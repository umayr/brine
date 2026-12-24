const { test, expect } = require('@playwright/test');

// Metrics history and Brine's own host (cmd/brine-fixture-hosts --history): This
// machine is an in-process synthetic agent, and the history is seeded with
// synthetic samples for it and for "media", with nothing recorded from 20 to 35
// minutes ago and from 30 to 36 hours ago. Nothing here reaches a real host.
const base = process.env.BRINE_HOSTS_HISTORY_BASE_URL;
const password = process.env.BRINE_VISUAL_PASSWORD;
test.skip(!base || !password, 'Hosts history fixture required');

let state;
test.beforeAll(async ({ browser }) => {
  const context = await browser.newContext();
  const page = await context.newPage();
  await page.goto(new URL('/login', base).href);
  await page.getByLabel('Username').fill('admin');
  await page.getByLabel('Password').fill(password);
  await page.getByRole('button', { name: /sign in|log in/i }).click();
  await expect(page).toHaveURL(new URL('/', base).href);
  state = await context.storageState();
  await context.close();
});

async function open(browser, path, { theme = 'dark', width = 1440 } = {}) {
  const context = await browser.newContext({ storageState: state, viewport: { width, height: 900 } });
  await context.addInitScript(t => localStorage.setItem('theme', t), theme);
  const page = await context.newPage();
  await page.goto(new URL(path, base).href);
  return { page, context };
}

const row = (page, name) => page.locator('[data-host-rows] [data-host]', { has: page.locator('.hosts-name', { hasText: new RegExp(`^${name}$`) }) });
const card = (page, key) => page.locator(`[data-chart-card="${key}"]`);
const noOverflow = async page => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);

// Hovers the CPU chart at a share of the plot's width, left to right.
async function hoverAt(page, share) {
  const box = await card(page, 'cpu').locator('[data-chart] svg').boundingBox();
  const left = 38, right = 8;
  await page.mouse.move(box.x + left + (box.width - left - right) * share, box.y + box.height / 2);
  return card(page, 'cpu').locator('.ui-chart-tip');
}

test('Brine\'s own host is listed first, with live metrics', async ({ browser }) => {
  const { page, context } = await open(browser, '/hosts');
  const first = page.locator('[data-host-rows] [data-host]').first();
  await expect(first).toHaveAttribute('data-host', 'local');
  await expect(first.locator('.hosts-name')).toHaveText('synthetic');
  await expect(first).toContainText('Docker 28.0.1');
  await expect(first.locator('[data-spark="cpu"] svg.ui-spark path.ui-chart-line').first()).toBeVisible();
  await expect(row(page, 'media')).toBeVisible();
  await first.locator('.hosts-name').click();
  await expect(page).toHaveURL(new URL('/hosts/local', base).href);
  await context.close();
});

test('Brine\'s own host has live charts and history, and no Edit or Revoke', async ({ browser }) => {
  const { page, context } = await open(browser, '/hosts/local');
  await expect(page.locator('h1 bdi')).toHaveText('synthetic');
  await expect(page.locator('h1 .ui-here')).toHaveText('here');
  await expect(page.locator('.hosts-meta')).toContainText("Brine's own");
  await expect(page.getByRole('button', { name: 'Edit' })).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Revoke' })).toHaveCount(0);
  await expect(page.locator('#host-summary a[href="/containers"]')).toBeVisible();
  await expect(card(page, 'cpu').locator('[data-chart] svg path.ui-chart-line').first()).toBeVisible();

  await page.getByRole('button', { name: '1 h' }).click();
  await expect(page.getByRole('button', { name: '1 h' })).toHaveAttribute('aria-pressed', 'true');
  await expect(page.getByRole('button', { name: 'Live · 15 min' })).toHaveAttribute('aria-pressed', 'false');
  await expect(card(page, 'cpu').locator('[data-sub]')).toHaveText(' average');
  await expect(card(page, 'cpu').locator('[data-value]')).toHaveText(/^\d+(\.\d)?%$/);
  // The 15 minutes with nothing recorded are a hatched band, never a zero line.
  await expect(card(page, 'cpu').locator('svg text', { hasText: 'not recorded' })).toBeVisible();
  for (const key of ['mem', 'disk', 'load']) await expect(card(page, key).locator('svg text', { hasText: 'not recorded' })).toBeVisible();
  // 20 to 35 minutes ago sits at about 0.4 to 0.65 of an hour wide plot.
  let tip = await hoverAt(page, 0.55);
  await expect(tip).toContainText('Not recorded');
  tip = await hoverAt(page, 0.9);
  await expect(tip).toContainText('%');
  await expect(tip).not.toContainText('Not recorded');
  // Keyboard reading.
  await card(page, 'cpu').locator('[data-chart]').focus();
  await page.keyboard.press('ArrowLeft');
  await expect(card(page, 'cpu').locator('[data-chart]')).toHaveAttribute('aria-valuetext', /%|Not recorded/);
  await expect(card(page, 'cpu').locator('[data-chart]')).toHaveAttribute('aria-label', /CPU, last hour, one point every 1 minutes/);
  // The values table lists steps, gaps included.
  await card(page, 'cpu').locator('.hosts-values summary').click();
  await expect(card(page, 'cpu').locator('[data-values] table tr')).toHaveCount(12);

  await page.getByRole('button', { name: '7 d' }).click();
  await expect(card(page, 'cpu').locator('[data-chart]')).toHaveAttribute('aria-label', /last 7 days, one point every 30 minutes/);
  // 30 to 36 hours ago is too narrow to label, but still hatched and read as such.
  await expect(card(page, 'cpu').locator('svg rect[fill="url(#history-hatch-cpu)"]')).toHaveCount(1);
  await expect(await hoverAt(page, (7 * 24 - 33) / (7 * 24))).toContainText('Not recorded');

  await page.getByRole('button', { name: 'Live · 15 min' }).click();
  await expect(card(page, 'cpu').locator('[data-sub]')).not.toHaveText(' average');
  await expect(card(page, 'cpu').locator('[data-chart] svg path.ui-chart-line').first()).toBeVisible();
  await expect(card(page, 'cpu').locator('svg text', { hasText: 'not recorded' })).toHaveCount(0);
  await noOverflow(page);
  await context.close();
});

test('a paired host charts its own history; one with nothing recorded says so', async ({ browser }) => {
  const { page, context } = await open(browser, '/hosts');
  const media = await row(page, 'media').getAttribute('data-host');
  const nodeB = await row(page, 'node-b').getAttribute('data-host');
  await page.goto(new URL('/hosts/' + media, base).href);
  await expect(page.locator('[data-history-foot]')).toContainText('never zero');
  await page.getByRole('button', { name: '24 h' }).click();
  await expect(card(page, 'disk').locator('[data-value]')).toHaveText(/^\d+(\.\d)?%$/);
  await expect(card(page, 'disk').locator('svg path.ui-chart-line').first()).toBeVisible();

  await page.goto(new URL('/hosts/' + nodeB, base).href);
  await page.getByRole('button', { name: '1 h' }).click();
  await expect(card(page, 'cpu').locator('[data-sub]')).toHaveText(' nothing recorded');
  await expect(card(page, 'cpu').locator('[data-value]')).toHaveText('—');
  await expect(card(page, 'cpu').locator('svg path.ui-chart-line')).toHaveCount(0);
  await expect(card(page, 'cpu').locator('svg text', { hasText: 'not recorded' })).toBeVisible();
  await context.close();
});

test('history on a narrow screen and in light theme', async ({ browser }) => {
  const { page, context } = await open(browser, '/hosts/local', { theme: 'light', width: 390 });
  await page.getByRole('button', { name: '24 h' }).click();
  await expect(card(page, 'cpu').locator('[data-sub]')).toHaveText(' average');
  await expect(page.getByRole('button', { name: '7 d' })).toBeVisible();
  await noOverflow(page);
  await page.screenshot({ path: test.info().outputPath('history-light-narrow.png'), fullPage: true });
  await context.close();
});

test('Settings shows the history file, its size and that backups include it', async ({ browser }) => {
  const { page, context } = await open(browser, '/settings/metrics-history');
  await expect(page.getByRole('navigation', { name: 'Settings sections' }).getByRole('link', { name: 'Metrics History' })).toHaveAttribute('aria-current', 'page');
  await expect(page.locator('#metrics-history')).toContainText('Recording');
  await expect(page.locator('#metrics-history code')).toContainText('metrics-history.db');
  await expect(page.locator('#metrics-history-size')).toContainText(/\d/);
  await expect(page.locator('#metrics-history')).toContainText('Included');
  await context.close();
});
