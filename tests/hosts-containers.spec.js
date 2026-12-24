const { test, expect } = require('@playwright/test');
const fs = require('node:fs');
const path = require('node:path');

// Containers across paired hosts (cmd/brine-fixture-hosts --containers): real
// manager connections to real agent code over synthetic engines. Nothing here
// reaches a real host or engine.
const base = process.env.BRINE_HOSTS_CONTAINERS_BASE_URL;
const password = process.env.BRINE_VISUAL_PASSWORD;
test.skip(!base || !password, 'Hosts containers fixture required');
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

async function open(browser, url, { theme = 'dark', width = 1440, height = 1000, prefs } = {}) {
  const context = await browser.newContext({ storageState: state, viewport: { width, height } });
  await context.addInitScript(([t, p]) => {
    localStorage.setItem('theme', t);
    if (p) localStorage.setItem('brine-live-updates', JSON.stringify(p));
  }, [theme, prefs]);
  const page = await context.newPage();
  await page.goto(new URL(url, base).href);
  await expect(page.locator('html')).toHaveAttribute('data-theme', theme);
  return { page, context };
}

const off = { enabled: false, interval: 5 };
const group = (page, name) => page.locator('[data-host-group]', { has: page.getByRole('heading', { name, exact: true }) });
const settled = async (page, name, st) => expect(group(page, name)).toHaveAttribute('data-host-state', st, { timeout: 15000 });
const noOverflow = async page => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
const fixture = (context, name, query) => context.request.post(new URL(`/__fixture/${name}?${query}`, base).href);
async function csrf(page) { return page.locator('meta[name="csrf-token"]').getAttribute('content'); }
async function snap(page, name) { if (shots) { fs.mkdirSync(shots, { recursive: true }); await page.screenshot({ path: path.join(shots, name + '.png'), fullPage: true }); } }

test('the list is one group for each host, this host first, with no Host column', async ({ browser }) => {
  const { page, context } = await open(browser, '/containers', { prefs: off });
  const order = await page.locator('[data-host-group] .ui-host-group-name').allTextContents();
  expect(order).toEqual(['synthetic', 'alpha', 'beta', 'ephemeral', 'gone', 'never', 'noengine', 'nås-ü 🚀', 'slow']);
  await expect(page.getByRole('columnheader', { name: 'Host' })).toHaveCount(0);
  await settled(page, 'synthetic', 'rows');
  await settled(page, 'alpha', 'rows');
  await expect(group(page, 'alpha').locator('.ui-host-group-count')).toHaveText('8');
  await expect(group(page, 'alpha').locator('tr[data-inventory-row]').nth(0)).toContainText('api');
  await expect(group(page, 'alpha').locator('tr[data-inventory-row]').nth(1)).toContainText('crashloop');
  await expect(group(page, 'alpha').locator('time[data-relative]')).toBeVisible();
  await expect(group(page, 'beta')).toContainText('Read-only');
  await settled(page, 'gone', 'disconnected');
  await expect(group(page, 'gone')).toContainText('gone is disconnected · last seen');
  await expect(group(page, 'gone')).toContainText("Containers can't be read.");
  await expect(group(page, 'gone').locator('.ui-host-group-count')).toHaveText('—');
  await settled(page, 'never', 'disconnected');
  await expect(group(page, 'never')).toContainText('Not seen since Brine started');
  await settled(page, 'noengine', 'unavailable');
  await settled(page, 'slow', 'timeout');
  await expect(group(page, 'slow')).toContainText("slow didn't answer in 5 s");
  await expect(group(page, 'slow').getByRole('button', { name: 'Retry' })).toBeVisible();
  await expect(group(page, 'slow').locator('.ui-host-group-count')).toHaveText('—');
  await snap(page, 'list-dark-1440');
  await context.close();
});

test('the filter hides groups with no match but not groups nobody could read', async ({ browser }) => {
  const { page, context } = await open(browser, '/containers', { prefs: off });
  await settled(page, 'alpha', 'rows');
  await settled(page, 'slow', 'timeout');
  await page.getByPlaceholder('Filter by name, image or stack').fill('nginx');
  await expect(group(page, 'alpha')).toBeVisible();
  await expect(group(page, 'beta')).toBeHidden();
  await expect(group(page, 'synthetic')).toBeHidden();
  for (const name of ['gone', 'never', 'noengine', 'slow']) await expect(group(page, name)).toBeVisible();
  await page.getByPlaceholder('Filter by name, image or stack').fill('');
  await page.getByRole('button', { name: /^Problems/ }).click();
  await expect(group(page, 'alpha').locator('tr[data-inventory-row]:not([hidden])')).toHaveCount(2);
  await expect(group(page, 'beta')).toBeHidden();
  await expect(group(page, 'gone')).toBeVisible();
  await context.close();
});

test('?host= shows and contacts only that host', async ({ browser }) => {
  const { page: probe, context: probeContext } = await open(browser, '/containers', { prefs: off });
  const id = await group(probe, 'beta').getAttribute('data-host-group');
  await probeContext.close();
  const { page, context } = await open(browser, '/containers?host=' + id, { prefs: off });
  const asked = [];
  page.on('request', request => { if (request.url().includes('/web/host-groups/')) asked.push(new URL(request.url()).pathname); });
  await settled(page, 'beta', 'rows');
  await expect(page.locator('[data-host-group]')).toHaveCount(1);
  expect(asked.every(p => p.endsWith(id))).toBe(true);
  const hosts = page.getByRole('navigation', { name: 'Host' });
  await expect(hosts.locator('summary')).toHaveText('beta');
  await hosts.locator('summary').click();
  await expect(hosts.locator('a[aria-current="true"]:visible')).toHaveText('beta');
  await hosts.getByRole('link', { name: /^synthetic/ }).click();
  await expect(page).toHaveURL(/host=local/);
  await expect(page.locator('[data-host-group]')).toHaveCount(1);
  await context.close();
});

test('the timer reads only the groups on screen, and one read at a time', async ({ browser }) => {
  const { page, context } = await open(browser, '/containers', { height: 520, prefs: { enabled: true, interval: 5 } });
  const ids = await page.locator('[data-host-group]').evaluateAll(list => list.map(e => [e.dataset.hostGroup, e.querySelector('.ui-host-group-name').textContent]));
  const idOf = Object.fromEntries(ids.map(([id, name]) => [name, id]));
  const asked = {};
  page.on('request', request => {
    const m = /\/web\/host-groups\/([^/?]+)/.exec(request.url());
    if (m) asked[m[1]] = (asked[m[1]] || 0) + 1;
  });
  await settled(page, 'alpha', 'rows');
  await page.waitForTimeout(11000);
  expect(asked[idOf.alpha]).toBeGreaterThanOrEqual(2);
  // slow is below the fold: read once when the page opened, and not again by the timer.
  expect(asked[idOf.slow] || 0).toBe(0);
  await group(page, 'slow').scrollIntoViewIfNeeded();
  await settled(page, 'slow', 'timeout');
  await expect.poll(() => asked[idOf.slow] || 0, { timeout: 12000 }).toBeGreaterThanOrEqual(1);
  // While it is being read (5 s), asking again starts nothing.
  const before = asked[idOf.slow];
  const live = page.locator('[data-live]');
  await live.click(); await live.click(); await live.click();
  await page.waitForTimeout(500);
  expect(asked[idOf.slow] - before).toBeLessThanOrEqual(1);
  await context.close();
});

test('a read that fails after rows were shown leaves them, dimmed, and says since when', async ({ browser }) => {
  const { page, context } = await open(browser, '/containers', { prefs: off });
  await settled(page, 'alpha', 'rows');
  await fixture(context, 'down', 'host=alpha&on=1');
  await page.locator('[data-live]').click();
  await settled(page, 'alpha', 'stale');
  await expect(group(page, 'alpha')).toContainText('Not updated since');
  await expect(group(page, 'alpha').locator('.ui-host-group-dim')).toBeVisible();
  await expect(group(page, 'alpha').locator('tr[data-inventory-row]')).toHaveCount(8);
  await snap(page, 'list-stale-dark-1440');
  await fixture(context, 'down', 'host=alpha&on=0');
  await page.locator('[data-live]').click();
  await settled(page, 'alpha', 'rows');
  await context.close();
});

test('the remote detail page has logs, metrics and no console', async ({ browser }) => {
  const { page, context } = await open(browser, '/containers', { prefs: off });
  await settled(page, 'alpha', 'rows');
  await group(page, 'alpha').getByRole('link', { name: 'web', exact: true }).click();
  await expect(page).toHaveURL(/\/hosts\/[0-9a-f]+\/containers\/[0-9a-f]{64}$/);
  const crumbs = page.getByRole('navigation', { name: 'Breadcrumb' });
  await expect(crumbs).toContainText('Containers');
  await expect(crumbs).toContainText('alpha');
  await expect(crumbs).toContainText('web');
  await expect(page.locator('#log-container')).toContainText('synthetic log line 1 from web', { timeout: 10000 });
  await expect(page.locator('#log-status')).toHaveText('live');
  await expect(page.getByText(/No console here/)).toBeVisible();
  await expect(page.getByRole('button', { name: 'Console' })).toHaveCount(0);
  await page.locator('#container-metrics-refresh').click();
  await expect(page.locator('#container-metrics')).toContainText('CPU');
  await snap(page, 'detail-dark-1440');
  await context.close();
});

test('stop and start an unmanaged container on a host', async ({ browser }) => {
  const { page, context } = await open(browser, '/containers', { prefs: off });
  await settled(page, 'alpha', 'rows');
  const row = () => group(page, 'alpha').locator('tr[data-inventory-row]', { has: page.getByRole('link', { name: 'web', exact: true }) });
  await row().getByRole('button', { name: 'Stop', exact: true }).click();
  await expect(row()).toContainText('Completed');
  await expect(row().getByRole('button', { name: 'Start', exact: true })).toBeVisible();
  await row().getByRole('button', { name: 'Start', exact: true }).click();
  await expect(row().getByRole('img', { name: 'Running' })).toBeVisible();
  // The same from the detail page.
  await row().getByRole('link', { name: 'web', exact: true }).click();
  await page.getByRole('button', { name: 'Stop', exact: true }).click();
  await expect(page.locator('#container-state')).toContainText('Completed');
  await page.getByRole('button', { name: 'Start', exact: true }).click();
  await expect(page.locator('#container-state')).toContainText('Running');
  await context.close();
});

test('a read-only host shows disabled buttons with the reason, and a forced request is refused', async ({ browser }) => {
  const { page, context } = await open(browser, '/containers', { prefs: off });
  await settled(page, 'beta', 'rows');
  const reason = "beta's agent is read-only. To allow changes, open Hosts → beta → Edit and run the new command with deploy access.";
  const row = group(page, 'beta').locator('tr[data-inventory-row]', { has: page.getByRole('link', { name: 'db', exact: true }) });
  const stop = row.getByRole('button', { name: 'Stop', exact: true });
  await expect(stop).toHaveAttribute('aria-disabled', 'true');
  await expect(stop).toBeVisible();
  const described = await stop.getAttribute('aria-describedby');
  await expect(page.locator('#' + described)).toHaveText(reason);
  const requests = [];
  page.on('request', request => { if (request.method() === 'POST') requests.push(request.url()); });
  await stop.click({ force: true });
  await page.waitForTimeout(300);
  expect(requests).toEqual([]);
  await expect(row.getByRole('img', { name: 'Running' })).toBeVisible();
  await snap(page, 'list-readonly-dark-1440');

  // The detail page says the same, and the server refuses a request made anyway.
  await row.getByRole('link', { name: 'db', exact: true }).click();
  await expect(page.getByText(reason).first()).toBeVisible();
  await expect(page.getByRole('button', { name: 'Restart' })).toHaveAttribute('aria-disabled', 'true');
  await snap(page, 'detail-readonly-dark-1440');
  const token = await csrf(page);
  const forced = await context.request.post(new URL(page.url().replace('/hosts/', '/web/hosts/') + '/stop', base).href, { headers: { 'X-CSRF-Token': token } });
  expect(forced.status()).toBe(403);
  expect(await forced.text()).toContain(reason);
  const withoutToken = await context.request.post(new URL(page.url().replace('/hosts/', '/web/hosts/') + '/stop', base).href);
  expect(withoutToken.status()).toBe(403);
  await context.close();
});

test('a Dill-managed container offers the emergency stop and nothing else', async ({ browser }) => {
  const { page, context } = await open(browser, '/containers', { prefs: off });
  await settled(page, 'alpha', 'rows');
  const managedText = 'Managed by Dill. Brine starts and restarts it through the agent only for a stack it deploys to this host.';
  const row = name => group(page, 'alpha').locator('tr[data-inventory-row]', { has: page.getByRole('link', { name, exact: true }) });
  await expect(row('grafana').getByRole('button', { name: 'Restart', exact: true })).toHaveAttribute('aria-disabled', 'true');
  await expect(row('grafana').getByRole('button', { name: 'Stop', exact: true })).toHaveCount(0);
  await expect(row('loki').getByRole('button', { name: 'Start', exact: true })).toHaveAttribute('aria-disabled', 'true');
  await expect(row('loki')).toContainText(managedText);
  // The agent refuses to stop itself, so the button is off and says why.
  const own = row('brine-agent').getByRole('button', { name: 'Stop', exact: true });
  await expect(own).toHaveAttribute('aria-disabled', 'true');
  await expect(own).toHaveAttribute('title', "This is the host's Brine agent; it can't stop or restart itself.");
  // A forged request still reaches the agent, which refuses it.
  const href = await row('brine-agent').getByRole('link', { name: 'brine-agent', exact: true }).getAttribute('href');
  const forced = await context.request.post(new URL(href.replace('/hosts/', '/web/hosts/') + '/stop', page.url()).href, { headers: { 'X-CSRF-Token': await csrf(page) } });
  expect(await forced.text()).toContain("it can't stop or restart itself");
  await expect(row('brine-agent').getByRole('img', { name: 'Running' })).toBeVisible();
  await snap(page, 'list-managed-dark-1440');
  await row('tempo').getByRole('button', { name: 'Emergency stop', exact: true }).click();
  await expect(row('tempo')).toContainText(/Stopped|Completed/);
  await expect(row('tempo').getByRole('button', { name: 'Start', exact: true })).toHaveAttribute('aria-disabled', 'true');
  await context.close();
});

test('a host that goes away becomes disconnected and the others carry on', async ({ browser }) => {
  const { page, context } = await open(browser, '/containers', { prefs: off });
  await settled(page, 'ephemeral', 'rows');
  await fixture(context, 'stop-agent', 'host=ephemeral');
  await page.waitForTimeout(500);
  await page.locator('[data-live]').click();
  await settled(page, 'ephemeral', 'disconnected');
  await expect(group(page, 'ephemeral')).toContainText('ephemeral is disconnected');
  await settled(page, 'alpha', 'rows');
  await context.close();
});

for (const theme of ['dark', 'light']) {
  test(`at 390 px in ${theme}: nothing overflows and the actions stay`, async ({ browser }) => {
    const { page, context } = await open(browser, '/containers', { theme, width: 390, height: 900, prefs: off });
    await settled(page, 'alpha', 'rows');
    await settled(page, 'slow', 'timeout');
    await noOverflow(page);
    await expect(page.getByRole('navigation', { name: 'Host' })).toBeVisible();
    await expect(group(page, 'alpha').getByRole('button', { name: 'Restart', exact: true }).first()).toBeVisible();
    await snap(page, `list-${theme}-390`);
    await group(page, 'alpha').getByRole('link', { name: 'web', exact: true }).click();
    await expect(page.locator('#log-container')).toContainText('synthetic log line', { timeout: 10000 });
    await noOverflow(page);
    await snap(page, `detail-${theme}-390`);
    await context.close();
  });
}

test('light theme at 1440', async ({ browser }) => {
  const { page, context } = await open(browser, '/containers', { theme: 'light', prefs: off });
  await settled(page, 'alpha', 'rows');
  await settled(page, 'slow', 'timeout');
  await snap(page, 'list-light-1440');
  await group(page, 'alpha').getByRole('link', { name: 'web', exact: true }).click();
  await expect(page.locator('#log-container')).toContainText('synthetic log line', { timeout: 10000 });
  await snap(page, 'detail-light-1440');
  await context.close();
});

test('a notice names a host with a non-ASCII name without garbling it', async ({ browser }) => {
  const name = 'nås-ü 🚀';
  const { page, context } = await open(browser, '/containers', { prefs: off });
  await settled(page, name, 'rows');
  await group(page, name).getByRole('link', { name: 'box', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'box', level: 1 })).toBeVisible();
  // The buttons are off on a read-only host, so ask the server the way a button would.
  await page.evaluate(() => {
    const url = location.pathname.replace('/hosts/', '/web/hosts/') + '/stop';
    window.htmx.ajax('POST', url, { target: '#host-action-notice', swap: 'none' });
  });
  const notice = page.locator('#host-action-notice');
  await expect(notice).toBeVisible();
  await expect(notice).toContainText(`${name}'s agent is read-only. To allow changes, open Hosts → ${name} → Edit and run the new command with deploy access.`);
  await context.close();
});

test('the filter is kept by the links between pages, and an unknown host says so', async ({ browser }) => {
  const { page, context } = await open(browser, '/containers?host=local', { prefs: off });
  const nav = page.getByRole('navigation', { name: 'Main navigation', exact: true });
  for (const [link, url] of [['Stacks', /\/stacks\?host=local$/], ['Hosts', /\/hosts\?host=local$/], ['Dashboard', /\/\?host=local$/], ['Containers', /\/containers\?host=local$/]]) {
    await nav.getByRole('link', { name: link, exact: true }).click();
    await expect(page).toHaveURL(url);
    await expect(page.getByRole('navigation', { name: 'Host' }).locator('a[aria-current="true"]').first()).toHaveAttribute('href', /[?&]host=local$/);
  }
  const answer = await page.goto(new URL('/stacks?host=nope', page.url()).href);
  expect(answer.status()).toBe(404);
  await expect(page.locator('main')).toContainText('not found');
  await context.close();
});
