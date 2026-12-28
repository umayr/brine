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
const group = (page, name) => page.locator('[data-host-group]', { has: page.locator('.ui-host-group-name', { hasText: new RegExp(`^${name}( \\d+)?$`) }) });
const settled = async (page, name, st) => expect(group(page, name)).toHaveAttribute('data-host-state', st, { timeout: 15000 });
const rows = (page, name) => group(page, name).locator('[data-inventory-row]');
const rowOf = (page, host, name) => group(page, host).locator(`[data-inventory-row][data-name="${name}"]`);
// Groups with nothing wrong start closed.
async function openGroups(page, host) {
  await expect(rows(page, host).first()).toBeAttached();
  const closed = group(page, host).locator('[data-ctr-open][aria-expanded="false"]');
  while (await closed.count()) await closed.first().click();
}
// Actions are on the container's page; this goes there from the list.
async function detail(page, host, name) {
  await openGroups(page, host);
  await rowOf(page, host, name).locator('.ui-opens-row').click();
  await rowOf(page, host, name).getByRole('link', { name, exact: true }).click();
  await expect(page.getByRole('heading', { name, level: 1 })).toBeVisible();
}
const actions = page => page.getByRole('group', { name: 'Container actions' });
const noOverflow = async page => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
const fixture = (context, name, query) => context.request.post(new URL(`/__fixture/${name}?${query}`, base).href);
async function csrf(page) { return page.locator('meta[name="csrf-token"]').getAttribute('content'); }
async function snap(page, name) { if (shots) { fs.mkdirSync(shots, { recursive: true }); await page.screenshot({ path: path.join(shots, name + '.png'), fullPage: true }); } }

test('the list is one group for each host, this host first, with no Host column', async ({ browser }) => {
  const { page, context } = await open(browser, '/containers', { prefs: off });
  // The count follows the name once the host has answered.
  const order = (await page.locator('[data-host-group] .ui-host-group-name').allTextContents()).map(name => name.replace(/ \d+$/, ''));
  expect(order).toEqual(['synthetic', 'alpha', 'beta', 'ephemeral', 'gone', 'never', 'noengine', 'nås-ü 🚀', 'slow']);
  await expect(page.getByRole('columnheader', { name: 'Host' })).toHaveCount(0);
  await settled(page, 'synthetic', 'rows');
  await settled(page, 'alpha', 'rows');
  await expect(group(page, 'alpha').locator('.ui-host-group-count')).toHaveText('8');
  // What is wrong is open without being asked, and comes first.
  const first = group(page, 'alpha').locator('[data-ctr-list] > li').first();
  await expect(first.locator('[data-ctr-open]')).toHaveAttribute('aria-expanded', 'true');
  await expect(first.locator('[data-inventory-row]').first()).toBeVisible();
  await expect(rowOf(page, 'alpha', 'api')).toBeVisible();
  await expect(rowOf(page, 'alpha', 'crashloop')).toBeVisible();
  await settled(page, 'gone', 'disconnected');
  // One that was not read has no count, and says why behind the words.
  await expect(group(page, 'gone').locator('.ui-host-group-count')).toHaveCount(0);
  await group(page, 'gone').getByRole('button', { name: 'Not connected' }).click();
  await expect(group(page, 'gone')).toContainText('Last seen');
  await settled(page, 'never', 'disconnected');
  await expect(group(page, 'never')).toContainText('Not connected');
  await settled(page, 'noengine', 'unavailable');
  await settled(page, 'slow', 'timeout');
  await group(page, 'slow').getByRole('button', { name: 'No answer' }).click();
  await expect(group(page, 'slow')).toContainText('Nothing came back in 5 s.');
  await expect(group(page, 'slow').getByRole('button', { name: 'Retry' })).toBeVisible();
  await expect(group(page, 'slow').locator('.ui-host-group-count')).toHaveCount(0);
  await snap(page, 'list-dark-1440');
  await context.close();
});

test('the filter hides groups with no match but not groups nobody could read', async ({ browser }) => {
  const { page, context } = await open(browser, '/containers', { prefs: off });
  await settled(page, 'alpha', 'rows');
  await settled(page, 'slow', 'timeout');
  await page.getByRole('searchbox', { name: 'Search containers' }).fill('nginx');
  await expect(group(page, 'alpha')).toBeVisible();
  await expect(group(page, 'beta')).toBeHidden();
  await expect(group(page, 'synthetic')).toBeHidden();
  for (const name of ['gone', 'never', 'noengine', 'slow']) await expect(group(page, name)).toBeVisible();
  await page.getByRole('searchbox', { name: 'Search containers' }).fill('');
  await page.getByRole('button', { name: /^Problems/ }).click();
  await expect(group(page, 'alpha').locator('[data-inventory-row]:visible')).toHaveCount(2);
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
  const opener = page.locator('[aria-controls="shell-hosts"]');
  await expect(opener).toHaveText(/beta$/);
  await opener.click();
  await expect(hosts.locator('a[aria-current="true"]:visible')).toHaveText('beta');
  await hosts.getByRole('link', { name: /^synthetic/ }).click();
  await expect(page).toHaveURL(/host=local/);
  await expect(page.locator('[data-host-group]')).toHaveCount(1);
  await context.close();
});

test('the timer reads only the groups on screen, and one read at a time', async ({ browser }) => {
  const { page, context } = await open(browser, '/containers', { height: 520, prefs: { enabled: true, interval: 5 } });
  const ids = await page.locator('[data-host-group]').evaluateAll(list => list.map(e => [e.dataset.hostGroup, e.querySelector('.ui-host-group-name').firstChild.textContent.trim()]));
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
  await expect(group(page, 'alpha')).toContainText('Not refreshed since');
  await expect(group(page, 'alpha').locator('.ui-host-group-dim')).toBeVisible();
  await expect(rows(page, 'alpha')).toHaveCount(8);
  await snap(page, 'list-stale-dark-1440');
  await fixture(context, 'down', 'host=alpha&on=0');
  await page.locator('[data-live]').click();
  await settled(page, 'alpha', 'rows');
  await context.close();
});

test('the remote detail page has logs, metrics and no console', async ({ browser }) => {
  const { page, context } = await open(browser, '/containers', { prefs: off });
  await settled(page, 'alpha', 'rows');
  await detail(page, 'alpha', 'web');
  await expect(page).toHaveURL(/\/hosts\/[0-9a-f]+\/containers\/[0-9a-f]{64}$/);
  const crumbs = page.getByRole('navigation', { name: 'Breadcrumb' });
  await expect(crumbs).toContainText('Containers');
  await expect(crumbs).toContainText('alpha');
  await expect(crumbs).toContainText('web');
  await expect(page.locator('#log-container')).toContainText('synthetic log line 1 from web', { timeout: 10000 });
  await expect(page.locator('#log-status')).toHaveText('live');
  await page.getByRole('heading', { level: 1 }).getByRole('button').click();
  await expect(page.locator('#console-remote-note')).toBeVisible();
  await expect(page.getByRole('button', { name: 'Console', exact: true })).toHaveCount(0);
  await page.locator('#container-metrics-refresh').click();
  await expect(page.locator('#container-metrics')).toContainText('CPU');
  await snap(page, 'detail-dark-1440');
  await context.close();
});

test('stop and start an unmanaged container on a host', async ({ browser }) => {
  const { page, context } = await open(browser, '/containers', { prefs: off });
  await settled(page, 'alpha', 'rows');
  await detail(page, 'alpha', 'web');
  const button = name => actions(page).getByRole('button', { name, exact: true });
  await button('Stop').click();
  await expect(page.locator('#container-state')).toContainText('Completed');
  await button('Start').click();
  await expect(page.locator('#container-state')).toContainText('Running');
  // The list says the same when read again.
  await page.goto(new URL('/containers', base).href);
  await settled(page, 'alpha', 'rows');
  await openGroups(page, 'alpha');
  await expect(rowOf(page, 'alpha', 'web').getByRole('img', { name: 'Running' })).toBeVisible();
  await context.close();
});

test('a read-only host shows disabled buttons with the reason, and a forced request is refused', async ({ browser }) => {
  const { page, context } = await open(browser, '/containers', { prefs: off });
  await settled(page, 'beta', 'rows');
  const reason = "beta's agent is read-only. To allow changes, open Hosts → beta → Edit and run the new command with deploy access.";
  // The list offers no action at all.
  await expect(group(page, 'beta').locator('[hx-post]')).toHaveCount(0);
  await openGroups(page, 'beta');
  await expect(rowOf(page, 'beta', 'db').getByRole('img', { name: 'Running' })).toBeVisible();
  await snap(page, 'list-readonly-dark-1440');
  await detail(page, 'beta', 'db');
  const stop = actions(page).getByRole('button', { name: 'Stop', exact: true });
  await expect(stop).toHaveAttribute('aria-disabled', 'true');
  await expect(stop).toBeVisible();
  const described = await stop.getAttribute('aria-describedby');
  await expect(page.locator('#' + described)).toHaveText(reason);
  const requests = [];
  page.on('request', request => { if (request.method() === 'POST') requests.push(request.url()); });
  await stop.click({ force: true });
  await page.waitForTimeout(300);
  expect(requests).toEqual([]);
  await page.getByRole('button', { name: 'No changes here' }).click();
  await expect(page.locator('#detail-why')).toHaveText(reason);
  await expect(actions(page).getByRole('button', { name: 'Restart' })).toHaveAttribute('aria-disabled', 'true');
  await snap(page, 'detail-readonly-dark-1440');
  // The server refuses a request made anyway.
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
  const button = name => actions(page).getByRole('button', { name, exact: true });
  const back = async name => {
    await page.goto(new URL('/containers', base).href);
    await settled(page, 'alpha', 'rows');
    await detail(page, 'alpha', name);
  };
  await detail(page, 'alpha', 'grafana');
  await expect(button('Restart')).toHaveAttribute('aria-disabled', 'true');
  await expect(button('Stop')).toHaveCount(0);
  await back('loki');
  await expect(button('Start')).toHaveAttribute('aria-disabled', 'true');
  await expect(page.locator('main')).toContainText(managedText);
  // The agent refuses to stop itself, so the button is off and says why.
  await back('brine-agent');
  await expect(button('Stop')).toHaveAttribute('aria-disabled', 'true');
  await expect(button('Stop')).toHaveAttribute('title', "This is the host's Brine agent; it can't stop or restart itself.");
  // A forged request still reaches the agent, which refuses it.
  const forced = await context.request.post(new URL(page.url().replace('/hosts/', '/web/hosts/') + '/stop', base).href, { headers: { 'X-CSRF-Token': await csrf(page) } });
  expect(await forced.text()).toContain("it can't stop or restart itself");
  await expect(page.locator('#container-state')).toContainText('Running');
  await snap(page, 'detail-managed-dark-1440');
  await back('tempo');
  await button('Emergency stop').click();
  await page.locator('#confirm-modal').getByRole('button', { name: 'Emergency stop' }).click();
  await expect(page.locator('#container-state')).toContainText(/Stopped|Completed/);
  await expect(button('Start')).toHaveAttribute('aria-disabled', 'true');
  await context.close();
});

test('a host that goes away becomes disconnected and the others carry on', async ({ browser }) => {
  const { page, context } = await open(browser, '/containers', { prefs: off });
  await settled(page, 'ephemeral', 'rows');
  await fixture(context, 'stop-agent', 'host=ephemeral');
  await page.waitForTimeout(500);
  await page.locator('[data-live]').click();
  await settled(page, 'ephemeral', 'disconnected');
  await expect(group(page, 'ephemeral')).toContainText('Not connected');
  await settled(page, 'alpha', 'rows');
  await context.close();
});

for (const theme of ['dark', 'light']) {
  test(`at 390 px in ${theme}: nothing overflows and the actions stay`, async ({ browser }) => {
    const { page, context } = await open(browser, '/containers', { theme, width: 390, height: 900, prefs: off });
    await settled(page, 'alpha', 'rows');
    await settled(page, 'slow', 'timeout');
    await noOverflow(page);
    await expect(page.locator('[aria-controls="shell-hosts"]')).toBeVisible();
    await snap(page, `list-${theme}-390`);
    await detail(page, 'alpha', 'web');
    await expect(actions(page).getByRole('button', { name: 'Restart', exact: true })).toBeInViewport({ ratio: 1 });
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
  await detail(page, 'alpha', 'web');
  await expect(page.locator('#log-container')).toContainText('synthetic log line', { timeout: 10000 });
  await snap(page, 'detail-light-1440');
  await context.close();
});

test('a notice names a host with a non-ASCII name without garbling it', async ({ browser }) => {
  const name = 'nås-ü 🚀';
  const { page, context } = await open(browser, '/containers', { prefs: off });
  await settled(page, name, 'rows');
  await detail(page, name, 'box');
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
    await expect(page.locator('[data-host-filter] a[aria-current="true"]')).toHaveAttribute('href', /[?&]host=local$/);
  }
  const answer = await page.goto(new URL('/stacks?host=nope', page.url()).href);
  expect(answer.status()).toBe(404);
  await expect(page.locator('main')).toContainText('not found');
  await context.close();
});

test('a host\'s unchanged answer is left alone, and one still being read goes on being read', async ({ browser }) => {
  const { page, context } = await open(browser, '/containers', { prefs: off });
  await settled(page, 'alpha', 'rows');
  const section = group(page, 'alpha');
  const [url, id] = await section.evaluate(element => [element.getAttribute('hx-get'), element.dataset.hostGroup]);
  const answer = (state, trigger) => `<section class="ui-host-group" id="hg-${id}" data-host-group="${id}" data-host-state="${state}" hx-get="${url}" hx-trigger="${trigger}" hx-swap="outerHTML" hx-sync="this:drop"><h2 class="ui-host-group-name">alpha</h2></section>`;
  let body = answer('timeout', 'inventory-refresh'), reads = 0;
  await page.route(new URL(url, base).href, route => { reads++; return route.fulfill({ contentType: 'text/html', body }); });
  const reread = () => section.evaluate(element => new Promise(resolve => {
    document.body.addEventListener('htmx:afterRequest', () => setTimeout(resolve), { once: true });
    htmx.trigger(element, 'inventory-refresh');
  }));
  await reread();
  await expect(section).toHaveAttribute('data-host-state', 'timeout');
  await section.evaluate(element => { window.drawnGroup = element; });
  await reread();
  expect(await page.evaluate(() => window.drawnGroup.isConnected)).toBe(true);
  body = answer('changed', 'load delay:1s, inventory-refresh');
  const before = reads;
  await reread();
  // Each answer is the same and asks for the next one.
  await expect.poll(() => reads - before, { timeout: 8000 }).toBeGreaterThanOrEqual(3);
  await context.close();
});
