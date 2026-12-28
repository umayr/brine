const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

// Synthetic hosts behind in-process agents, over the real host manager
// (cmd/brine-fixture-hosts). Nothing here reaches a real host.
const base = process.env.BRINE_HOSTS_FIXTURE_BASE_URL;
const password = process.env.BRINE_VISUAL_PASSWORD;
test.skip(!base || !password, 'Hosts fixture required');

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

async function open(browser, path, { theme = 'dark', width = 1440, prefs } = {}) {
  const context = await browser.newContext({ storageState: state, viewport: { width, height: 900 } });
  await context.addInitScript(([t, p]) => {
    localStorage.setItem('theme', t);
    if (p) localStorage.setItem('brine-live-updates', JSON.stringify(p));
    // Count the streams the page opens and closes.
    const Native = window.EventSource;
    window.__streams = { opened: 0, open: 0, urls: [] };
    window.EventSource = class extends Native {
      constructor(url, init) {
        super(url, init);
        window.__streams.opened++; window.__streams.open++; window.__streams.urls.push(String(url));
        const close = this.close.bind(this);
        let closed = false;
        this.close = () => { if (!closed) { closed = true; window.__streams.open--; } close(); };
      }
    };
  }, [theme, prefs]);
  const page = await context.newPage();
  await page.goto(new URL(path, base).href);
  await expect(page.locator('html')).toHaveAttribute('data-theme', theme);
  return { page, context };
}

const row = (page, name) => page.locator(`[data-host-rows] [data-host][data-name="${name}"]`);
async function hostId(page, name) {
  return row(page, name).getAttribute('data-host');
}
const noOverflow = async page => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);

test('the list shows every state as its own thing', async ({ browser }) => {
  const { page, context } = await open(browser, '/hosts');
  await expect(page.getByRole('link', { name: 'Hosts', exact: true })).toHaveAttribute('aria-current', 'page');
  const fig = (name, key) => row(page, name).locator(`[data-fig="${key}"]`);
  const says = name => row(page, name).locator('.ui-lines-says');
  const facts = name => row(page, name).locator('.ui-lines-more');
  // One that is fine is a mark and a name; what is known of it is behind the line.
  await expect(row(page, 'nas').getByRole('img', { name: 'Connected' })).toBeVisible();
  await expect(says('nas').locator('.ui-word:visible')).toHaveCount(0);
  await expect(facts('nas')).toContainText('read-only');
  await expect(facts('node-b')).toContainText('Docker 27.3.1');
  await expect(facts('node-b')).not.toContainText('read-only');
  for (const [name, level, words] of [['attic', 'wrong', 'refused'], ['lab-1', 'wrong', 'engine unavailable'], ['node-c', 'unknown', 'not connected'], ['spare', 'unknown', 'not connected']]) {
    await expect(row(page, name)).toHaveAttribute('data-level', level);
    await expect(says(name)).toContainText(words);
  }
  await expect(facts('attic')).toContainText('v0.43.0');
  await expect(facts('lab-1')).toContainText('engine');
  await expect(facts('node-c')).toContainText('Last seen');
  await expect(facts('node-c')).toContainText('Podman 5.3.0');
  // Unknown is left out, never a zero.
  for (const key of ['cpu', 'mem', 'disk']) await expect(fig('spare', key)).toHaveCount(0);
  await expect(facts('spare')).not.toContainText('Last seen');
  await expect(row(page, 'spare')).not.toContainText('0%');
  // Its reason opens in place.
  await row(page, 'node-c').locator('.ui-opens-row').click();
  await expect(facts('node-c')).toBeVisible();
  // Live hosts draw sparklines and an engine-disk value from what they report.
  await expect(row(page, 'node-b').locator('[data-spark="cpu"] svg.ui-spark path.ui-chart-line')).toBeVisible();
  await expect(row(page, 'node-b').locator('[data-spark="mem"] svg.ui-spark')).toBeVisible();
  await expect(fig('node-b', 'disk').locator('.ui-meter-value')).toHaveText(/^\d+%$/);
  await expect(fig('node-b', 'disk').locator('.ui-meter-fig')).toHaveClass(/ui-meter-hot/); // 90% and above
  await context.close();
});

test('the engine of a live sample can be missing without being zero', async ({ browser }) => {
  const { page, context } = await open(browser, '/hosts');
  const labRow = row(page, 'lab-1');
  await expect(labRow.locator('.ui-lines-says')).toContainText('engine unavailable');
  await expect(labRow.locator('[data-fig="disk"] [data-wait]')).toHaveText(/not reported/, { timeout: 15000 });
  await expect(labRow.locator('[data-fig="disk"] .ui-meter-value')).toBeHidden();
  await context.close();
});

test('keyboard: rows, chord and palette', async ({ browser }) => {
  const { page, context } = await open(browser, '/hosts');
  await page.keyboard.press('j');
  await expect(page.locator('[data-host][aria-selected="true"]')).toHaveCount(1);
  const first = await page.locator('[data-host][aria-selected="true"]').getAttribute('data-href');
  await page.keyboard.press('Enter');
  await expect(page).toHaveURL(new URL(first, base).href);
  await page.waitForLoadState('load');
  // The URL changes when the navigation commits, before the new page's script
  // listens for keys; a key typed earlier is lost. So every key that follows a
  // navigation waits for the page to load.
  await page.keyboard.press('g');
  await page.keyboard.press('h');
  await expect(page).toHaveURL(/\/hosts$/);
  await page.waitForLoadState('load');
  await page.keyboard.press('ControlOrMeta+k');
  await expect(page.locator('#palette')).toBeVisible();
  await page.locator('#palette-input').fill('add host');
  await expect(page.locator('#palette').getByRole('option', { name: /Add host/ })).toBeVisible();
  await page.keyboard.press('Enter');
  await expect(page.locator('#host-dialog')).toBeVisible();
  await context.close();
});

test('detail page: an engine disk 90% full or more is said, below that nothing is', async ({ browser }) => {
  const { page, context } = await open(browser, '/hosts');
  const id = await hostId(page, 'node-b');
  let available = 40;
  let served = 0;
  await page.route('**/web/hosts/stream?**', route => { served++; return route.fulfill({
    contentType: 'text/event-stream',
    body: `retry: 60000\nevent: sample\ndata: ${JSON.stringify({ host: id, sampled_at: Date.now(), engine_set: true, disk_total: 100, disk_available: available })}\n\n`,
  }); });
  await page.goto(new URL('/hosts/' + id, base).href);
  const alert = page.locator('[data-host-state="disk 95%"]');
  const reading = page.getByRole('heading', { name: 'Disk 60%' });
  await expect(reading).toBeVisible();
  await expect(alert).toHaveCount(0);
  available = 5;
  await page.reload();
  await expect(page.getByRole('heading', { name: 'Disk 95%' })).toBeVisible();
  expect(served).toBeGreaterThanOrEqual(2);
  await context.close();
});

test('detail page: facts, four live charts, tooltip and keyboard reading', async ({ browser }) => {
  const { page, context } = await open(browser, '/hosts');
  const id = await hostId(page, 'node-b');
  await page.goto(new URL('/hosts/' + id, base).href);
  await expect(page.locator('h1')).toHaveText('node-b');
  await page.getByRole('heading', { level: 1 }).getByRole('button').click();
  const facts = page.locator('#host-facts');
  await expect(page.locator('#host-reported')).toContainText('Deploy');
  for (const fact of ['Docker 27.3.1', 'Ubuntu 24.04', '16 CPUs', '64 GiB']) await expect(facts).toContainText(fact);
  await expect(page.locator('#host-agent')).toContainText('0.25.0');
  await expect(page.locator('[data-host-limits]')).toContainText('Free disk');
  await expect(page.getByRole('button', { name: '24 h' })).toBeDisabled();
  await expect(page.getByRole('button', { name: '7 d' })).toBeDisabled();
  await expect(page.getByRole('button', { name: 'History off' })).toBeVisible();
  for (const key of ['cpu', 'mem', 'disk', 'load']) {
    await expect(page.locator(`[data-chart="${key}"] svg path.ui-chart-line`).first()).toBeVisible();
  }
  await expect(page.locator('[data-chart-card="disk"] h3')).toContainText('Disk');
  await expect(page.locator('[data-chart-card="cpu"] [data-value]')).toHaveText(/^\d+%$/);
  const chart = page.locator('[data-chart="cpu"]');
  const box = await chart.boundingBox();
  await page.mouse.move(box.x + box.width * 0.6, box.y + 40);
  await expect(chart.locator('.ui-chart-tip')).toBeVisible();
  await expect(chart.locator('.ui-chart-tip b')).toHaveText(/^\d+%$/);
  await expect(chart.locator('.ui-chart-tip span')).toHaveText(/^\d\d:\d\d:\d\d$/);
  await page.mouse.move(0, 0);
  await chart.focus();
  await page.keyboard.press('ArrowLeft');
  await expect(chart.locator('.ui-chart-tip')).toBeVisible();
  // A text alternative for every chart.
  await page.getByRole('heading', { name: /^Memory/ }).getByRole('button').click();
  await expect(page.locator('[data-chart-card="mem"] [data-values] tr').first()).toContainText(/\d\d:\d\d:\d\d/);
  await expect(page.locator('[data-chart-card="mem"] [data-values] tr').first()).toContainText(/GiB of 64 GiB used/);
  // Narrowing the window shrinks the charts with it.
  await page.setViewportSize({ width: 390, height: 844 });
  await expect.poll(() => page.locator('.ui-app-main').evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(0);
  await context.close();
});

test('detail page: disconnected shows what it last reported, labelled', async ({ browser }) => {
  const { page, context } = await open(browser, '/hosts');
  const id = await hostId(page, 'node-c');
  await page.goto(new URL('/hosts/' + id, base).href);
  const state = page.locator('[data-host-state="not connected"]');
  await expect(state).toHaveClass(/ui-alert-unknown/);
  await expect(state).toContainText('last seen');
  await page.getByRole('heading', { level: 1 }).getByRole('button').click();
  await expect(page.locator('#host-facts')).toContainText('Podman 5.3.0');
  await expect(page.locator('[data-chart]')).toHaveCount(0);
  await context.close();
});

test('detail page: not seen since Brine started', async ({ browser }) => {
  const { page, context } = await open(browser, '/hosts');
  const spare = await hostId(page, 'spare');
  await page.goto(new URL('/hosts/' + spare, base).href);
  await expect(page.locator('[data-host-state="not connected"]')).not.toContainText('last seen');
  await page.getByRole('heading', { level: 1 }).getByRole('button').click();
  const facts = page.locator('#host-facts');
  await expect(facts).toContainText('Added');
  await expect(facts).not.toContainText(/Access|Engine|Last seen/);
  await context.close();
});

test('an agent of another version is refused wherever the host is met, with the command that upgrades it', async ({ browser }) => {
  const { page, context } = await open(browser, '/hosts');
  await expect(row(page, 'attic').locator('.ui-lines-says')).toContainText('refused');
  await page.goto(new URL('/hosts/' + await hostId(page, 'attic'), base).href);
  await expect(page.locator('[data-host-state="refused"]')).toHaveClass(/ui-alert-wrong/);
  await expect(page.getByRole('alert').first()).toContainText('Its agent runs Brine v0.43.0 and this Brine is v0.44.0');
  const upgrade = page.locator('#host-agent [data-host-upgrade]');
  await expect(upgrade.locator('pre')).toContainText('brine-agent');
  await expect(upgrade.locator('pre')).not.toContainText('BRINE_JOIN');
  await expect(upgrade.getByRole('button', { name: 'Copy the command' })).toHaveAttribute('data-copy', await upgrade.locator('pre').textContent());
  await page.goto(new URL(stackPath('photos', 'attic'), base).href);
  const refused = page.getByRole('alert').filter({ has: page.getByRole('link', { name: 'attic' }) });
  await refused.getByRole('button', { name: 'was refused' }).click();
  await expect(refused.getByText('Its agent runs Brine v0.43.0 and this Brine is v0.44.0')).toBeVisible();
  // One thing to do, for both stacks there.
  await page.goto(new URL('/attention', base).href);
  await expect(page.locator('.ui-alert', { hasText: 'v0.43.0' })).toHaveCount(1);
  await expect(page.locator('.ui-alert', { hasText: 'v0.43.0' })).toContainText('attic');
  await context.close();
});

test('a different engine resets the series and says so', async ({ browser }) => {
  test.setTimeout(60000);
  const { page, context } = await open(browser, '/hosts');
  await page.goto(new URL('/hosts/' + await hostId(page, 'build'), base).href);
  await expect(page.locator('[data-chart="cpu"] path.ui-chart-line').first()).toBeVisible();
  const notice = page.locator('[data-chart-notice]');
  await expect(notice).toBeVisible({ timeout: 30000 });
  await expect(notice).toContainText('engine on this host changed');
  await expect(notice).toContainText('Earlier readings were from a different engine and were cleared');
  // Only readings from the new engine remain.
  await page.getByRole('heading', { name: /^CPU/ }).getByRole('button').click();
  expect(await page.locator('[data-chart-card="cpu"] [data-values] tr').count()).toBeLessThan(12);
  await context.close();
});

test('a host that goes quiet is marked stale from when Brine last heard', async ({ browser }) => {
  test.setTimeout(60000);
  const { page, context } = await open(browser, '/hosts');
  await page.goto(new URL('/hosts/' + await hostId(page, 'flaky'), base).href);
  await expect(page.locator('[data-chart="cpu"] path.ui-chart-line').first()).toBeVisible();
  await expect(page.locator('[data-chart-card="cpu"] [data-sub]')).toHaveText('last reported', { timeout: 40000 });
  await expect(page.locator('[data-chart="cpu"]')).toContainText(/no data since \d\d:\d\d/);
  await expect(page.locator('[data-live-note]').first()).toContainText(/no reading since \d\d:\d\d/);
  await context.close();
});

test('streams follow the Live updates preference, the dialog and visibility', async ({ browser }) => {
  const { page, context } = await open(browser, '/hosts');
  await expect.poll(() => page.evaluate(() => window.__streams.open)).toBe(1);
  expect(await page.evaluate(() => window.__streams.urls[0])).toMatch(/interval=5/);
  await page.locator('[data-host-open]').click();
  await expect.poll(() => page.evaluate(() => window.__streams.open)).toBe(0);
  await page.locator('[data-host-close]').first().click();
  await expect.poll(() => page.evaluate(() => window.__streams.open)).toBe(1);
  await context.close();

  const off = await open(browser, '/hosts', { prefs: { enabled: false, interval: 5 } });
  await expect(off.page.locator('[data-hosts-live]').first()).toContainText('Live updates are off');
  await off.page.waitForTimeout(1500);
  expect(await off.page.evaluate(() => window.__streams.opened)).toBe(0);
  // Manual refresh is always there: it samples once, then stops.
  await off.page.getByRole('button', { name: 'Refresh' }).click();
  await expect.poll(() => off.page.evaluate(() => window.__streams.urls.some(u => u.includes('once=1')))).toBe(true);
  await expect(row(off.page, 'node-b').locator('[data-spark="cpu"] svg circle')).toBeVisible({ timeout: 15000 });
  await expect.poll(() => off.page.evaluate(() => window.__streams.open)).toBe(0);
  await off.context.close();

  const ten = await open(browser, '/hosts', { prefs: { enabled: true, interval: 30 } });
  await expect.poll(() => ten.page.evaluate(() => window.__streams.urls[0] || '')).toMatch(/interval=30/);
  await ten.context.close();
});

test.describe('add a host', () => {
  test('warns about deploy access and an address that points at this computer', async ({ browser }) => {
    const { page, context } = await open(browser, '/hosts');
    await page.locator('[data-host-open]').click();
    const dialog = page.locator('#host-dialog');
    await expect(dialog.getByLabel('Read-only')).toBeChecked();
    await expect(dialog.locator('[data-deploy-warning]')).toBeHidden();
    await dialog.getByRole('radio', { name: 'Deploy' }).check();
    await expect(dialog.locator('[data-deploy-warning]')).toContainText('close to root on that host');
    await expect(dialog.getByLabel('Engine', { exact: true })).toHaveValue('docker');
    // The fixture is served from 127.0.0.1, which another host cannot reach.
    await expect(dialog.locator('input[name=host]')).toHaveCount(0);
    await expect(dialog.locator('#host-brine-url')).toHaveValue(new URL(base).origin);
    await expect(dialog.locator('[data-url-warning]')).toBeVisible();
    await dialog.locator('#host-brine-url').fill('https://brine.example.test');
    await expect(dialog.locator('[data-url-warning]')).toBeHidden();
    await dialog.locator('#host-brine-url').fill('http://[::1]:8080');
    await expect(dialog.locator('[data-url-warning]')).toBeVisible();
    await context.close();
  });

  test('allows consoles only with deploy access, and puts the flag in the command', async ({ browser }) => {
    const { page, context } = await open(browser, '/hosts');
    await page.locator('[data-host-open]').click();
    const dialog = page.locator('#host-dialog');
    const box = dialog.getByLabel('Allow consoles');
    await expect(box).toBeHidden();
    await expect(box).not.toBeChecked();
    await dialog.getByRole('radio', { name: 'Deploy' }).check();
    await expect(box).toBeVisible();
    await box.check();
    await dialog.getByLabel('Engine', { exact: true }).selectOption('podman');
    await expect(box).toBeVisible();
    await expect(box).toBeChecked();
    await dialog.getByLabel('Engine', { exact: true }).selectOption('docker');
    await dialog.locator('[name=name]').fill('console-box');
    await dialog.locator('#host-brine-url').fill('https://brine.example.test');
    await dialog.getByRole('button', { name: 'Create command' }).click();
    await expect(dialog.locator('[data-command]')).toContainText('agent --self-upgrade --allow-console');
    await context.close();
  });

  test('lets a read-only agent upgrade by itself only when ticked', async ({ browser }) => {
    const { page, context } = await open(browser, '/hosts');
    await page.locator('[data-host-open]').click();
    const dialog = page.locator('#host-dialog');
    const box = dialog.locator('[name=self_upgrade]');
    await dialog.locator('[name=access][value=deploy]').check();
    await expect(box).toBeHidden();
    await dialog.locator('[name=access][value=read-only]').check();
    await expect(box).not.toBeChecked();
    await box.focus();
    await page.keyboard.press('Space');
    await dialog.locator('[name=name]').fill('upgrading-box');
    await dialog.locator('#host-brine-url').fill('https://brine.example.test');
    await dialog.getByRole('button', { name: 'Create command' }).click();
    await expect(dialog.locator('[data-command]')).toContainText('agent --self-upgrade');
    await context.close();
  });

  test('shows the command once and keeps it out of every URL and store', async ({ browser }) => {
    const { page, context } = await open(browser, '/hosts');
    const responses = [];
    page.on('response', r => { if (r.url().endsWith('/hosts/join')) responses.push(r); });
    const requested = [];
    page.on('request', r => requested.push(r.url()));
    await page.locator('[data-host-open]').click();
    const dialog = page.locator('#host-dialog');
    await dialog.getByLabel('Name').fill('media-2');
    await dialog.locator('#host-brine-url').fill('https://brine.example.test');
    await dialog.getByRole('button', { name: 'Create command' }).click();
    const command = dialog.locator('[data-command]');
    await expect(command).toContainText('BRINE_JOIN=');
    await expect(dialog.locator('[data-step="result"]')).toContainText('It works once, until');
    await expect(dialog.locator('[data-result-status]')).toContainText('Waiting for the host');
    const secret = (await command.innerText()).match(/BRINE_JOIN=(\S+)/)[1];
    expect(responses[0].headers()['cache-control']).toBe('no-store');
    expect(responses[0].status()).toBe(200);
    // Not in the address, history, any storage, cookies or any other request.
    expect(page.url()).not.toContain(secret);
    const stored = await page.evaluate(() => JSON.stringify([localStorage, sessionStorage, document.cookie, performance.getEntriesByType('resource').map(e => e.name)]));
    expect(stored).not.toContain(secret);
    expect(requested.filter(u => u.includes(secret))).toEqual([]);
    await page.evaluate(() => { document.querySelector('[data-command]').textContent = 'BRINE_JOIN=masked'; });
    // The host is not listed until its command has run.
    await dialog.getByRole('button', { name: 'Done' }).click();
    await expect(row(page, 'media-2')).toHaveCount(0);
    // Closing clears it; opening again starts clean.
    await page.locator('[data-host-open]').click();
    await expect(dialog.locator('[data-command]')).toHaveText('');
    await expect(dialog.locator('[data-step="form"]')).toBeVisible();
    await context.close();
  });

  test('shows what Brine refuses, in the dialog', async ({ browser }) => {
    const { page, context } = await open(browser, '/hosts');
    await page.locator('[data-host-open]').click();
    const dialog = page.locator('#host-dialog');
    await dialog.getByLabel('Name').fill('x'.repeat(64));
    await dialog.locator('#host-brine-url').fill('not a url');
    await dialog.locator('#host-brine-url').evaluate(el => { el.type = 'text'; });
    await dialog.getByRole('button', { name: 'Create command' }).click();
    await expect(dialog.locator('[data-host-error]')).toContainText('address for Brine');
    await expect(dialog.locator('[data-step="form"]')).toBeVisible();
    await context.close();
  });

  test('change says what the command does on the host', async ({ browser }) => {
    const { page, context } = await open(browser, '/hosts');
    const id = await hostId(page, 'node-b');
    await page.goto(new URL('/hosts/' + id, base).href);
    await page.locator('#host-change').click();
    const dialog = page.locator('#host-dialog');
    await expect(dialog.locator('[data-step="result"]')).toContainText('It replaces the agent that runs there; the host keeps its identity.');
    // The dialog names the host by its ID, and has no name to change.
    await expect(dialog.locator('input[name=host]')).toHaveValue(id);
    await expect(dialog.locator('input[name=name]')).toHaveCount(0);
    await expect(dialog.getByRole('radio', { name: 'Deploy' })).toBeChecked();
    await context.close();
  });
});

// The dialog says added or updated only for what changed after the command was created.
// The join response is invented; the polled pages are the real ones, changed on request.
async function stubJoin(page, name) {
  // A new host's command answers with the name that was asked for.
  await page.route('**/hosts/join', route => route.fulfill({
    status: 200, contentType: 'application/json', headers: { 'Cache-Control': 'no-store' },
    body: JSON.stringify({ command: 'BRINE_JOIN=synthetic-not-a-command', created_at: new Date().toISOString(), expires_at: new Date(Date.now() + 600000).toISOString(), name: name || new URLSearchParams(route.request().postData()).get('name') }),
  }));
}
async function changePolled(page, pattern, change) {
  let on = false;
  await page.route(pattern, async route => {
    const request = route.request();
    if (request.headers().accept !== 'text/html') return route.continue();
    const response = await route.fetch();
    await route.fulfill({ response, body: on ? change(await response.text()) : await response.text() });
  });
  return () => { on = true; };
}
const waiting = page => page.locator('#host-dialog [data-result-status]');
// The polled page as it looks once the host has used a command made just before.
const joinedNow = html => html.replace(/data-joined="[^"]*"/g, () => `data-joined="${new Date().toISOString()}"`);
const newRow = (id, name) => `<div data-row data-host="${id}" data-name="${name}" data-joined="${new Date().toISOString()}">${name}</div></main>`;

test.describe('the dialog reports what it has seen', () => {
  test('add: a host of that name is not "added" until it has joined since the command', async ({ browser }) => {
    test.setTimeout(40000);
    const { page, context } = await open(browser, '/hosts');
    await stubJoin(page);
    const appear = await changePolled(page, '**/hosts', html =>
      html.replace('</main>', newRow('b3-new-id', 'nas')));
    await page.locator('[data-host-open]').click();
    const dialog = page.locator('#host-dialog');
    await dialog.getByLabel('Name').fill('nas');
    await dialog.locator('#host-brine-url').fill('https://brine.example.test');
    await dialog.getByRole('button', { name: 'Create command' }).click();
    await expect(waiting(page)).toContainText('Waiting for the host');
    await page.waitForTimeout(7500);
    await expect(waiting(page)).toContainText('Waiting for the host');
    await expect(waiting(page)).not.toContainText('added');
    appear();
    await expect(waiting(page)).toHaveText('nas added', { timeout: 10000 });
    await context.close();
  });

  test('a second command does not show the first one\'s status', async ({ browser }) => {
    test.setTimeout(40000);
    const { page, context } = await open(browser, '/hosts');
    await stubJoin(page);
    const appear = await changePolled(page, '**/hosts', html =>
      html.replace('</main>', newRow('b3-first-id', 'first')));
    const create = async name => {
      await page.locator('[data-host-open]').click();
      const dialog = page.locator('#host-dialog');
      await dialog.getByLabel('Name').fill(name);
      await dialog.locator('#host-brine-url').fill('https://brine.example.test');
      await dialog.getByRole('button', { name: 'Create command' }).click();
      return dialog;
    };
    const first = await create('first');
    await expect(waiting(page)).toContainText('Waiting for the host'); // the snapshot is taken
    appear();
    await expect(waiting(page)).toHaveText('first added', { timeout: 10000 });
    await first.getByRole('button', { name: 'Done' }).click();
    await create('second');
    await expect(waiting(page)).toContainText('Waiting for the host');
    await expect(waiting(page)).not.toContainText('added');
    await context.close();
  });

  test('an answer that arrives after the dialog was closed is ignored', async ({ browser }) => {
    test.setTimeout(40000);
    const { page, context } = await open(browser, '/hosts');
    await stubJoin(page);
    let hold = false, release, held = 0;
    const gate = new Promise(resolve => { release = resolve; });
    await page.route('**/hosts', async route => {
      if (route.request().headers().accept !== 'text/html' || !hold) return route.continue();
      held++;
      const response = await route.fetch();
      const html = (await response.text()).replace('</main>', newRow('b3-late-id', 'late'));
      await gate;
      await route.fulfill({ response, body: html });
    });
    const create = async name => {
      await page.locator('[data-host-open]').click();
      const dialog = page.locator('#host-dialog');
      await dialog.getByLabel('Name').fill(name);
      await dialog.locator('#host-brine-url').fill('https://brine.example.test');
      await dialog.getByRole('button', { name: 'Create command' }).click();
      return dialog;
    };
    const first = await create('late');
    hold = true;
    await expect.poll(() => held, { timeout: 10000 }).toBeGreaterThan(0); // an answer is now in flight
    await first.getByRole('button', { name: 'Done' }).click();
    hold = false;
    await create('late');
    release();
    await page.waitForTimeout(1500);
    await expect(waiting(page)).toContainText('Waiting for the host');
    await expect(waiting(page)).not.toContainText('added');
    await context.close();
  });

  test('edit: "updated" needs a join since the command, even with the same name and access', async ({ browser }) => {
    test.setTimeout(40000);
    const { page, context } = await open(browser, '/hosts');
    const id = await hostId(page, 'node-b');
    await page.goto(new URL('/hosts/' + id, base).href);
    await stubJoin(page, 'node-b');
    const edit = async access => {
      await page.locator('#host-change').click();
      const dialog = page.locator('#host-dialog');
      await dialog.getByRole('radio', { name: access === 'deploy' ? 'Deploy' : 'Read-only' }).check();
      await dialog.locator('#host-brine-url').fill('https://brine.example.test');
      await dialog.getByRole('button', { name: 'Create command' }).click();
      await expect(waiting(page)).toContainText('Waiting for the host');
      return dialog;
    };
    // The old agent is still connected, with the same access.
    const rejoined = await changePolled(page, '**/hosts/' + id, joinedNow);
    const dialog = await edit('deploy');
    await page.waitForTimeout(7500);
    await expect(waiting(page)).toContainText('Waiting for the host');
    await expect(waiting(page)).not.toContainText('updated');
    rejoined();
    await expect(waiting(page)).toHaveText('node-b updated', { timeout: 10000 });
    await dialog.getByRole('button', { name: 'Done' }).click();
    await page.unroute('**/hosts/' + id);

    // A new access, shown by a connected host.
    const changed = await changePolled(page, '**/hosts/' + id, html => joinedNow(html).replace('data-access="deploy"', 'data-access="read-only"'));
    await edit('read-only');
    await page.waitForTimeout(4000);
    await expect(waiting(page)).not.toContainText('updated');
    changed();
    await expect(waiting(page)).toHaveText('node-b updated', { timeout: 10000 });
    await context.close();
  });

  test('edit: a disconnected host showing last known values is not "updated"', async ({ browser }) => {
    test.setTimeout(40000);
    const { page, context } = await open(browser, '/hosts');
    const id = await hostId(page, 'node-c');
    await page.goto(new URL('/hosts/' + id, base).href);
    await stubJoin(page, 'node-c');
    const changed = await changePolled(page, '**/hosts/' + id, joinedNow);
    await page.locator('#host-change').click();
    const dialog = page.locator('#host-dialog');
    await dialog.locator('#host-brine-url').fill('https://brine.example.test');
    await dialog.getByRole('button', { name: 'Create command' }).click();
    changed();
    await page.waitForTimeout(7500);
    await expect(waiting(page)).not.toContainText('updated');
    await context.close();
  });
});

test('removing a host needs the typed name and says what it does not cancel', async ({ browser }) => {
  const { page, context } = await open(browser, '/hosts');
  const id = await hostId(page, 'disposable');
  await page.goto(new URL('/hosts/' + id, base).href);
  await page.getByRole('button', { name: 'Remove host' }).click();
  const dialog = page.locator('#host-revoke-dialog');
  await expect(dialog).toContainText('Commands already created');
  await expect(dialog).toContainText('stop working when they expire, within 15 minutes');
  const go = dialog.getByRole('button', { name: 'Remove host' });
  await expect(go).toBeDisabled();
  await dialog.getByLabel(/Type/).fill('Disposable');
  await expect(go).toBeDisabled();
  await dialog.getByLabel(/Type/).fill('disposable');
  await expect(go).toBeEnabled();
  await go.click();
  await expect(page).toHaveURL(new URL('/hosts', base).href);
  await expect(row(page, 'disposable')).toHaveCount(0);
  await expect(row(page, 'node-b')).toBeVisible();
  const missing = await page.goto(new URL('/hosts/' + id, base).href);
  expect(missing.status()).toBe(404);
  await expect(page.getByText('Host not found')).toBeVisible();
  await context.close();
});

for (const theme of ['dark', 'light']) {
  test(`phone layout keeps actions and values visible in ${theme}`, async ({ browser }) => {
    const { page, context } = await open(browser, '/hosts', { theme, width: 390 });
    await expect(page.getByRole('button', { name: 'Add host' })).toBeVisible();
    await expect(page.getByRole('button', { name: 'Refresh' })).toBeVisible();
    for (const key of ['cpu', 'mem', 'disk']) await expect(row(page, 'node-b').locator(`[data-fig="${key}"] .ui-meter-value`)).toHaveText(/^\d+%$/);
    await noOverflow(page);
    await page.goto(new URL('/hosts/' + await hostId(page, 'node-b'), base).href);
    await expect(page.getByRole('button', { name: 'Remove host' })).toBeVisible();
    await expect(page.locator('[data-chart="cpu"] path.ui-chart-line').first()).toBeVisible();
    await noOverflow(page);
    const stroke = await page.locator('[data-chart="cpu"] path.ui-chart-line').first().evaluate(el => getComputedStyle(el).stroke);
    expect(stroke).not.toBe('none');
    await context.close();
  });
}

test('a host is renamed by keyboard, and a taken name is refused', async ({ browser }) => {
  const { page, context } = await open(browser, '/hosts');
  const id = await hostId(page, 'node-b');
  await page.goto(new URL('/hosts/' + id, base).href);
  const name = page.locator('#host-rename');
  await name.fill('node-c');
  await name.press('Enter');
  await expect(page.locator('.hosts-settings .ui-save-answer')).toContainText('Another host is called node-c. Choose another name. Nothing was changed.');
  await name.fill('renamed-box');
  await name.press('Enter');
  await page.waitForURL('**/hosts/' + id + '?saved=name');
  await expect(page.locator('h1')).toHaveText('renamed-box');
  await expect(page.locator('.hosts-settings .ui-save-answer')).toContainText('Renamed.');
  // The other tests know it by its first name.
  await page.locator('#host-rename').fill('node-b');
  await page.locator('#host-rename').press('Enter');
  await expect(page.locator('h1')).toHaveText('node-b');
  // Narrow, nothing is cut off at the side.
  await page.setViewportSize({ width: 390, height: 844 });
  await expect.poll(() => page.locator('.ui-app-main').evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(0);
  await context.close();
});
