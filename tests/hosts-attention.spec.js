const { test, expect } = require('@playwright/test');

// Container problems on paired hosts in Attention (cmd/brine-fixture-hosts
// --containers, a server of its own): real agent code over synthetic engines.
// alpha has an unhealthy and a restarting container, slow answers after the
// read deadline, gone and never are disconnected, noengine has no engine.
const base = process.env.BRINE_HOSTS_ATTENTION_BASE_URL;
const password = process.env.BRINE_VISUAL_PASSWORD;
test.skip(!base || !password, 'Hosts attention fixture required');
test.describe.configure({ mode: 'serial' });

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

async function open(browser, url, { theme = 'dark', width = 1440, height = 1000 } = {}) {
  const context = await browser.newContext({ storageState: state, viewport: { width, height } });
  await context.addInitScript(t => localStorage.setItem('theme', t), theme);
  const page = await context.newPage();
  return { page, context, go: () => page.goto(new URL(url, base).href) };
}

// The alerts of the Dashboard and of the Needs attention page. alpha's containers
// are in no stack of Brine's, so they stand under Other containers.
const alerts = '.attention-needs .ui-alert, [aria-label="What needs you"] .ui-alert, .other-containers .ui-alert';
const item = (page, title, kind) => page.locator(alerts, { has: page.locator('.ui-alert-text > b', { hasText: title }) }).filter({ has: page.locator('.ui-alert-text > span:not(.sr-only):not(.relative-time)', { hasText: kind }) });

test('Attention reads the paired hosts once when opened and tells a host from its containers', async ({ browser }) => {
  const { page, context, go } = await open(browser, '/attention');
  const reads = [];
  page.on('request', r => { if (r.url().includes('/web/attention/hosts')) reads.push(r.url()); });
  await go();
  // Before the read: the page names what it is reading, and lists no remote container.
  const queue = page.locator('#attention-queue');
  await expect(queue).toHaveAttribute('aria-busy', 'true');
  await expect(page.locator('[data-unread]')).toContainText('Reading the containers on');
  // After it, within the slow host's deadline.
  await expect(queue).not.toHaveAttribute('aria-busy', 'true', { timeout: 15000 });
  await expect(item(page, 'api', 'Unhealthy')).toContainText('on alpha');
  await expect(item(page, 'api', 'Unhealthy')).not.toContainText('example/');
  await expect(item(page, 'api', 'Unhealthy')).not.toContainText('read');
  // The queue replaced itself, and its new times are relative too.
  await expect(item(page, 'gone', 'Host disconnected').locator('time')).toHaveText(/ago|just now/);
  await expect(item(page, 'crashloop', 'Restarting')).toBeVisible();
  await expect(item(page, 'slow', 'Containers not read')).toContainText('timed out');
  await expect(item(page, 'gone', 'Host disconnected')).toBeVisible();
  await expect(item(page, 'noengine', 'Engine unavailable')).toBeVisible();
  await expect(item(page, 'beta', '')).toHaveCount(0);
  await expect(page.locator('[data-unread]')).toHaveCount(0);
  await expect(page.locator('#attention-count')).toHaveText(String(await page.locator('.attention-needs .ui-alert').count()));
  // The remote container opens on its host.
  await expect(item(page, 'api', 'Unhealthy').locator('.ui-alert-text > b a')).toHaveAttribute('href', /^\/hosts\/[0-9a-f]+\/containers\//);
  expect(reads).toHaveLength(1);
  await context.close();
});

test('the pill counts what pages read, and the Dashboard shows it, never polling the hosts', async ({ browser }) => {
  const { page, context, go } = await open(browser, '/');
  const reads = [];
  page.on('request', r => { if (r.url().includes('/web/attention/hosts')) reads.push(r.url()); });
  await page.clock.install();
  await go();
  await expect(item(page, 'api', 'Unhealthy')).toBeVisible({ timeout: 15000 });
  await expect(page.locator('#attention-pill')).toHaveAttribute('data-count', /[1-9]\d*/);
  await page.clock.runFor(120000);
  expect(reads.length).toBeLessThanOrEqual(1);
  await context.close();
});

for (const theme of ['light', 'dark']) {
  test(`${theme} 390px: the queue fits`, async ({ browser }) => {
    const { page, context, go } = await open(browser, '/attention', { theme, width: 390, height: 844 });
    await go();
    await expect(item(page, 'api', 'Unhealthy')).toBeVisible({ timeout: 15000 });
    expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
    await page.screenshot({ path: test.info().outputPath(`attention-${theme}.png`), fullPage: true });
    await context.close();
  });
}
