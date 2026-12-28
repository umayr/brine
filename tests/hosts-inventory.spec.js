const { test, expect } = require('@playwright/test');
const fs = require('node:fs');
const path = require('node:path');

// Images, networks, volumes and the counts across paired hosts
// (cmd/brine-fixture-hosts --containers). Synthetic engines behind the real agent.
const base = process.env.BRINE_HOSTS_INVENTORY_BASE_URL;
const password = process.env.BRINE_VISUAL_PASSWORD;
test.skip(!base || !password, 'Hosts inventory fixture required');
test.describe.configure({ mode: 'serial' });

const shots = process.env.BRINE_SHOTS_DIR;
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

async function open(browser, url, { theme = 'dark', width = 1440, height = 1000, prefs = { enabled: false, interval: 5 } } = {}) {
  const context = await browser.newContext({ storageState: state, viewport: { width, height } });
  await context.addInitScript(([t, p]) => {
    localStorage.setItem('theme', t);
    localStorage.setItem('brine-live-updates', JSON.stringify(p));
  }, [theme, prefs]);
  const page = await context.newPage();
  await page.goto(new URL(url, base).href);
  await expect(page.locator('html')).toHaveAttribute('data-theme', theme);
  return { page, context };
}
const group = (page, name) => page.locator('[data-host-group]', { has: page.locator('.ui-host-group-name', { hasText: new RegExp(`^${name}( \\d+)?$`) }) });
const settled = (page, name, st) => expect(group(page, name)).toHaveAttribute('data-host-state', st, { timeout: 15000 });
const noOverflow = async page => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
async function snap(page, name) { if (shots) { fs.mkdirSync(shots, { recursive: true }); await page.screenshot({ path: path.join(shots, name + '.png'), fullPage: true }); } }
const hostId = async (page, name) => (await group(page, name).getAttribute('data-host-group'));

test('images are grouped by host, and the same image has its own size on each', async ({ browser }) => {
  const { page, context } = await open(browser, '/resources/images');
  // The count follows the name once the host has answered.
  const order = (await page.locator('[data-host-group] .ui-host-group-name').allTextContents()).map(name => name.replace(/ \d+$/, ''));
  expect(order).toEqual(['synthetic', 'alpha', 'beta', 'ephemeral', 'gone', 'never', 'noengine', 'nu_box-1.lan', 'slow']);
  for (const name of ['synthetic', 'alpha', 'beta']) await settled(page, name, 'rows');
  await expect(group(page, 'alpha').locator('[data-inventory-row][data-name="nginx:1.27"]')).toContainText('192.0 MB');
  await expect(group(page, 'beta').locator('[data-inventory-row][data-name="nginx:1.27"]')).toContainText('188.0 MB');
  await settled(page, 'gone', 'disconnected');
  await expect(group(page, 'gone')).toContainText('Not connected');
  await settled(page, 'slow', 'timeout');
  await expect(group(page, 'slow')).toContainText('No answer');
  // A filter hides groups that have rows and no match; groups that are not in a rows state stay.
  await page.getByPlaceholder('Filter images').fill('postgres');
  await expect(group(page, 'alpha')).toBeHidden();
  await expect(group(page, 'beta')).toBeVisible();
  await expect(group(page, 'gone')).toBeVisible();
  await expect(group(page, 'slow')).toBeVisible();
  await snap(page, 'images-1440-dark');
  await context.close();
});

test('Remove unused names the host whose review it opens', async ({ browser }) => {
  for (const [width, theme] of [[1440, 'dark'], [390, 'light']]) {
    const { page, context } = await open(browser, '/resources/images', { width, theme });
    for (const name of ['alpha', 'beta', 'ephemeral']) await settled(page, name, 'rows');
    const [alpha, beta, ephemeral] = [await hostId(page, 'alpha'), await hostId(page, 'beta'), await hostId(page, 'ephemeral')];
    await page.locator('[data-chip="unused"]').press('Enter');
    const opener = page.locator('[aria-controls="images-remove-unused"]');
    await opener.press('Enter');
    const menu = page.locator('#images-remove-unused');
    await expect(menu.locator(`a[href="/resources/disk?host=${ephemeral}"]`)).toHaveText('On ephemeral');
    // A host is not offered when its agent only reads, or nothing there is known to be unused.
    await expect(menu.locator(`a[href="/resources/disk?host=${beta}"]`)).toHaveCount(0);
    await expect(menu.locator(`a[href="/resources/disk?host=${alpha}"]`)).toBeHidden();
    await expect(menu).toBeInViewport({ ratio: 1 });
    await noOverflow(page);
    await snap(page, `images-remove-unused-${width}-${theme}`);
    await page.keyboard.press('Escape');
    await expect(menu).toBeHidden();
    await expect(opener).toBeFocused();
    await context.close();
  }
});

test('?host= narrows the images page to one host', async ({ browser }) => {
  const { page, context } = await open(browser, '/resources/images');
  const id = await hostId(page, 'beta');
  await page.goto(new URL('/resources/images?host=' + id, base).href);
  await expect(page.locator('[data-host-group]')).toHaveCount(1);
  await settled(page, 'beta', 'rows');
  expect(await hostId(page, 'beta')).toBe(id);
  await context.close();
});

test('the pull dialog has a Host select with unavailable hosts disabled and the reason', async ({ browser }) => {
  const { page, context } = await open(browser, '/resources/images');
  await page.getByRole('button', { name: 'Pull image' }).click();
  const select = page.locator('#pull-host');
  await expect(select.locator('option', { hasText: 'beta' })).toBeDisabled();
  await expect(select.locator('option', { hasText: 'beta' })).toHaveText('beta · read-only agent');
  await expect(select.locator('option', { hasText: 'gone' })).toHaveText('gone · not connected');
  await expect(select.locator('option', { hasText: 'nu_box-1.lan' })).toBeDisabled();
  // A paired host takes registry credentials for one pull, like this host.
  const ephemeral = await select.locator('option', { hasText: 'ephemeral' }).getAttribute('value');
  await select.selectOption(ephemeral);
  await expect(page.locator('[data-pull-creds]')).toBeVisible();
  await snap(page, 'pull-dialog-1440-dark');
  await page.locator('#pull-ref').fill('redis:7');
  await page.locator('#pull-submit').click();
  await expect(page.locator('#pull-output')).toContainText('finished reporting pull progress');
  await page.keyboard.press('Escape');
  await expect(group(page, 'ephemeral').locator('[data-inventory-row][data-name="redis:7"]')).toBeVisible({ timeout: 15000 });
  await context.close();
});

test('a forced pull to a read-only host is refused, with a non-ASCII name intact', async ({ browser }) => {
  const { page, context } = await open(browser, '/resources/images');
  await page.getByRole('button', { name: 'Pull image' }).click();
  await page.locator('#pull-host').evaluate(el => {
    const option = [...el.options].find(o => o.textContent.startsWith('nu_box'));
    option.disabled = false;
    el.value = option.value;
    el.dispatchEvent(new Event('change'));
  });
  await page.locator('#pull-ref').fill('alpine');
  await page.locator('#pull-submit').click();
  await expect(page.locator('#pull-output')).toContainText("nu_box-1.lan's agent is read-only");
  await context.close();
});

test('networks and volumes are grouped, an unreadable list is not an empty one', async ({ browser }) => {
  const { page, context } = await open(browser, '/resources/volumes');
  for (const name of ['synthetic', 'alpha', 'beta', 'nu_box-1.lan']) await settled(page, name, 'rows');
  await expect(group(page, 'alpha')).toContainText('probably unused');
  await expect(group(page, 'beta')).toContainText('Volumes not readable');
  await expect(group(page, 'beta')).not.toContainText('No volumes');
  await expect(group(page, 'ephemeral')).toContainText('No volumes');
  await expect(group(page, 'nu_box-1.lan')).toContainText('Use not fully known');
  await expect(page.getByRole('button', { name: /remove|delete|prune/i })).toHaveCount(0);
  await snap(page, 'volumes-1440-dark');
  await page.getByRole('navigation', { name: 'Resources' }).getByRole('link', { name: 'Networks' }).click();
  await settled(page, 'alpha', 'rows');
  await expect(group(page, 'alpha')).toContainText('probably unused');
  await snap(page, 'networks-1440-dark');
  await context.close();
});

test('the Hosts page counts what the host holds, and shows none when it cannot be read', async ({ browser }) => {
  const { page, context } = await open(browser, '/hosts');
  await page.getByRole('link', { name: 'Open alpha', exact: true }).click();
  const summary = page.locator('#host-summary');
  await expect(summary).toContainText('running', { timeout: 15000 });
  await expect(summary.getByRole('link', { name: /Images/ })).toHaveText(/^Images\s*3$/);
  await expect(summary.getByRole('link', { name: /Containers/ })).toHaveAttribute('href', /\/containers\?host=/);
  await snap(page, 'host-summary-1440-dark');
  await page.goto(new URL('/hosts', base).href);
  await page.getByRole('link', { name: 'Open gone', exact: true }).click();
  await expect(page.locator('[data-host-state="not connected"]')).toBeVisible();
  await expect(summary.locator('a')).toHaveText(['Containers', 'Images', 'Networks', 'Volumes']);
  await context.close();
});

test('the dashboard and attention show hosts that are not answering', async ({ browser }) => {
  const { page, context } = await open(browser, '/');
  await expect(page.locator('#headline-behind')).toContainText(/\d+ of \d+ hosts answer\./, { timeout: 20000 });
  await expect(page.locator('#headline-behind')).not.toContainText('All ');
  await snap(page, 'dashboard-1440-dark');
  await page.goto(new URL('/attention', base).href);
  await expect(page.locator('main')).toContainText('Not connected');
  await expect(page.getByRole('link', { name: /gone/ }).first()).toBeVisible();
  await context.close();
});

for (const theme of ['dark', 'light']) {
  test(`390 px in the ${theme} theme`, async ({ browser }) => {
    for (const [url, shot] of [['/resources/images', 'images'], ['/resources/networks', 'networks'], ['/resources/volumes', 'volumes'], ['/', 'dashboard']]) {
      const { page, context } = await open(browser, url, { theme, width: 390, height: 844 });
      if (url !== '/') await settled(page, 'alpha', 'rows');
      else await expect(page.locator('#headline-behind')).toContainText('hosts answer.', { timeout: 20000 });
      await noOverflow(page);
      await snap(page, `${shot}-390-${theme}`);
      await context.close();
    }
    const { page, context } = await open(browser, '/hosts', { theme, width: 390, height: 844 });
    const alpha = page.locator('[data-host][data-name="alpha"]');
    await alpha.locator('.ui-opens-row').click();
    await alpha.getByRole('link', { name: 'Open alpha' }).click();
    await expect(page.locator('#host-summary')).toContainText('running', { timeout: 15000 });
    await noOverflow(page);
    await snap(page, `host-390-${theme}`);
    await context.close();
  });
}

test('the palette lists each host for the owner', async ({ browser }) => {
  const { page, context } = await open(browser, '/');
  const pages = await (await context.request.get(new URL('/web/palette', base).href)).json();
  const labels = pages.pages.map(p => p.label);
  for (const l of ['Containers on alpha', 'Images on alpha', 'Networks on alpha', 'Volumes on alpha']) expect(labels).toContain(l);
  await page.close();
  await context.close();
});
