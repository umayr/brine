const { test, expect } = require('@playwright/test');
const { startScenarios } = require('./helpers/scenario-fixture.cjs');
const { testPort } = require('./helpers/ports.cjs');
const { stackPath } = require('./helpers/stack.cjs');
const fixtureBase = process.env.BRINE_FIXTURE_BASE_URL;

// Scenario fixtures (cmd/brine-fixture --scenario) on the ports assigned to this page group.
let fixtures;
test.describe.configure({ mode: 'serial' });
test.beforeAll(async () => { fixtures = await startScenarios({ busy: testPort(112), clear: testPort(113), one: testPort(115), unavailable: testPort(114), many: testPort(120) }); });
test.afterAll(() => fixtures?.stop());

// The alerts of the Dashboard and of the Needs attention page.
const alerts = '[aria-label="Needs attention"] .ui-alert, [aria-label="What needs you"] .ui-alert';
// The containers of other tools, listed apart on both pages.
const others = '.other-containers .ui-alert';
const item = (page, title) => page.locator(alerts).filter({ has: page.locator('.ui-alert-text b', { hasText: title }) });

test('attention counts the stacks, and lists containers of other tools apart, wrong first', async ({ page }) => {
  await page.goto(fixtures.urls.busy + '/');
  const panel = page.getByRole('list', { name: 'What needs you' });
  await expect(panel).toBeVisible();
  const rows = panel.locator('.ui-alert');
  await expect(rows).toHaveCount(2);
  await expect(page.getByRole('heading', { level: 1 })).toHaveText(/^2 need you/);
  expect(await rows.evaluateAll(els => els.map(el => el.dataset.attention))).toEqual(['err', 'warn']);
  // Both are drawn as wrong: a restarting container is.
  await expect(panel.locator('.ui-alert-wrong')).toHaveCount(2);
  await expect(item(page, 'observability')).toContainText('2 failing');
  await expect(item(page, 'observability')).toContainText('prometheus: Exited (137) 18 minutes ago');

  // The others stand below the stacks, under their own heading.
  const apart = page.getByRole('region', { name: 'Other containers' });
  await expect(apart.locator('.ui-alert')).toHaveCount(6);
  expect((await apart.boundingBox()).y).toBeGreaterThan((await page.locator('[data-stack-list]').boundingBox()).y);
  // An unmanaged container that exited 0 is a finished job, not a problem.
  await expect(apart).not.toContainText('adhoc-job');

  await page.goto(fixtures.urls.busy + '/attention');
  await expect(page.getByRole('heading', { level: 1 })).toHaveText(/^Needs attention\s*2$/);
  expect(await page.locator(alerts).evaluateAll(els => els.map(el => el.dataset.attention))).toEqual(['err', 'warn']);
  // Unknown is its own level, after what is wrong, with the reported text kept raw.
  const levels = await apart.locator('.ui-alert').evaluateAll(els => els.map(el => el.dataset.attention));
  expect(levels).toEqual(['err', 'err', 'warn', 'warn', 'unknown', 'unknown']);
  const other = name => page.locator(others).filter({ has: page.locator('.ui-alert-text b', { hasText: name }) });
  await expect(other('mystery')).toContainText('unknown');
  await expect(other('mystery')).toHaveClass(/ui-alert-unknown/);
  await expect(other('edge')).toContainText('Engine did not report a state');
  await expect(page.getByRole('navigation', { name: 'Breadcrumb' })).toContainText('Dashboard');
  // The dashboard stays the current section; Esc returns to it.
  await expect(page.getByRole('navigation', { name: 'Main navigation' }).getByRole('link', { name: 'Dashboard' })).toHaveAttribute('aria-current', 'page');
  await page.keyboard.press('Escape');
  await expect(page).toHaveURL(fixtures.urls.busy + '/');
});

test('attention rows open from the keyboard and by click, with one named action each', async ({ page }) => {
  await page.goto(fixtures.urls.busy + '/');
  const rows = page.locator(alerts);
  await expect(rows).toHaveCount(2);
  await page.keyboard.press('j');
  await expect(rows.first()).toHaveAttribute('aria-selected', 'true');
  await page.keyboard.press('j');
  await page.keyboard.press('Enter');
  await expect(page).toHaveURL(/\/stacks\/local\/media$/);
  await page.goBack();
  // The words open the reason; the rest of the line opens the page.
  const scratch = page.locator(others).filter({ hasText: 'scratch' });
  await scratch.locator('.ui-opens').click();
  await expect(scratch.locator('.ui-alert-more')).toBeVisible();
  await scratch.click();
  await expect(page).toHaveURL(/\/containers\//);
  await page.goBack();
  await expect(page.getByRole('link', { name: 'Open: observability 2 failing' })).toHaveAttribute('href', stackPath('observability'));
  await expect(page.getByRole('link', { name: 'Open: old-cron crashed' })).toBeVisible();
});

test('the header pill counts what is Brine\'s, with error styling when any of it failed', async ({ page }) => {
  await page.goto(fixtures.urls.busy + '/');
  const pill = page.locator('#attention-pill');
  await expect(pill).toBeVisible();
  await expect(pill).toContainText('2');
  await expect(pill).toHaveAttribute('data-level', 'wrong');
  await expect(pill).toHaveAttribute('href', '/');
  await expect(page).toHaveTitle(/^\(2\) Dashboard/);
  // Every page gets it, loaded lazily.
  await page.goto(fixtures.urls.busy + '/resources/images');
  await expect(page.locator('#attention-pill')).toContainText('2');
  await expect(page).toHaveTitle(/^\(2\) Images/);
  // Failed containers of other tools alone show no pill.
  await page.goto(fixtures.urls.many + '/');
  await expect(page.locator(others)).toHaveCount(2);
  await expect(pill).toBeHidden();
  await page.goto(fixtures.urls.many + '/attention');
  await expect(page.getByText('Nothing needs you')).toBeVisible();
  await expect(page.locator(others)).toHaveCount(2);
});

test('a single problem keeps its count; a calm inventory says all is fine and has no pill', async ({ page }) => {
  await page.goto(fixtures.urls.clear + '/');
  await expect(page.getByRole('heading', { level: 1 })).toHaveText(/^(All fine|\d+ stopped)$/);
  await expect(page.locator(alerts)).toHaveCount(0);
  await expect(page.locator('#attention-pill')).toBeHidden();
  await expect(page).toHaveTitle(/^Dashboard/);
  await page.goto(fixtures.urls.clear + '/attention');
  await expect(page.getByText('Nothing needs you')).toBeVisible();

  await page.goto(fixtures.urls.one + '/');
  const pill = page.locator('#attention-pill');
  await expect(pill).toContainText('1');
  await expect(pill).toHaveAttribute('data-level', 'wrong');
});

test('containers that could not be read are not known, with the time they were tried, never fine', async ({ page }) => {
  await page.goto(fixtures.urls.unavailable + '/');
  const panel = page.getByRole('list', { name: 'What needs you' });
  await expect(panel.locator('.ui-alert[data-attention="unknown"]')).toContainText('Containers not read');
  await expect(panel.locator('.ui-alert[data-attention="err"]')).toHaveCount(0);
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Containers could not be read');
  await page.locator('.ui-head-title .ui-opens').click();
  const counts = page.locator('#headline-behind');
  await expect(counts).toContainText("This machine's containers could not be read.");
  await expect(counts).not.toContainText('containers run');
  await expect(page.locator('[data-stack]')).toHaveCount(3);
  const stamp = panel.locator('time[data-relative]').first();
  await expect(stamp).toHaveText(/ago|in |just now/);
  await expect(stamp).toHaveAttribute('title', /UTC|\d{4}/);
  await stamp.focus();
  await expect(stamp.locator('+ .exact-time')).toBeVisible();
});

test('the pill count refreshes at the live-update cadence and pauses while hidden, in a dialog or when off', async ({ page }) => {
  let counts = 0;
  let next = 3;
  await page.route('**/web/attention/count', route => {
    counts++;
    return route.fulfill({ contentType: 'text/html', body: `<a id="attention-pill" class="ui-count" href="/" data-count="${next}" data-level="wrong" aria-label="${next} need attention"><b>${next}</b></a>` });
  });
  await page.clock.install();
  await page.goto(fixtureBase + '/containers');
  await expect(page.locator('#attention-pill')).toContainText('3');
  await expect(page).toHaveTitle(/^\(3\) /);
  expect(counts).toBe(1);
  next = 5;
  await page.clock.fastForward(5200);
  await expect(page.locator('#attention-pill')).toContainText('5');
  await expect(page).toHaveTitle(/^\(5\) /);
  expect(counts).toBe(2);
  // A dialog under review suspends polling.
  await page.evaluate(() => document.getElementById('keys-dialog').showModal());
  next = 6;
  await page.clock.fastForward(12000);
  expect(counts).toBe(2);
  await page.evaluate(() => document.getElementById('keys-dialog').close());
  await page.clock.fastForward(5200);
  await expect(page.locator('#attention-pill')).toContainText('6');
  // Turning live updates off stops it; the title keeps the last value read.
  await page.evaluate(() => { localStorage.setItem('brine-live-updates', JSON.stringify({ enabled: false, interval: 5 })); window.dispatchEvent(new StorageEvent('storage', { key: 'brine-live-updates' })); });
  const seen = counts;
  next = 9;
  await page.clock.fastForward(30000);
  expect(counts).toBe(seen);
  await expect(page.locator('#attention-pill')).toContainText('6');
});

test('a failed count read keeps the previous pill instead of reporting zero', async ({ page }) => {
  let fail = false;
  await page.route('**/web/attention/count', route => fail
    ? route.fulfill({ status: 503 })
    : route.fulfill({ contentType: 'text/html', body: '<a id="attention-pill" class="ui-count" href="/" data-count="4" data-level="wrong"><b>4</b></a>' }));
  await page.clock.install();
  await page.goto(fixtureBase + '/');
  await expect(page.locator('#attention-pill')).toContainText('4');
  fail = true;
  await page.clock.fastForward(5200);
  await expect(page.locator('#attention-pill')).toContainText('4');
  await expect(page.locator('#attention-pill')).toBeVisible();
  await expect(page).toHaveTitle(/^\(4\) /);
});

for (const colorScheme of ['light', 'dark']) {
  test(`attention panel on a phone keeps every action visible and does not overflow: ${colorScheme}`, async ({ page }, testInfo) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await page.emulateMedia({ colorScheme });
    await page.goto(fixtures.urls.busy + '/');
    const rows = page.locator(`${alerts}, ${others}`);
    await expect(rows).toHaveCount(8);
    for (const action of await rows.locator('.ui-button').all()) {
      // Below the fold is fine; cut off sideways is not.
      await action.evaluate(el => el.scrollIntoView({ block: 'center', inline: 'nearest' }));
      await expect(action).toBeInViewport({ ratio: 1 });
    }
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
    await page.screenshot({ path: testInfo.outputPath('attention-mobile.png'), fullPage: true });
  });
}

test('attention honours reduced motion and has no animation of its own', async ({ page }) => {
  await page.emulateMedia({ reducedMotion: 'reduce' });
  // The header pill is swapped in after load by a lazy count fetch (attention.js). Read the styles only
  // from the settled DOM, with the panel and the swapped-in pill present, so the check can neither run
  // against a node about to be replaced nor pass over an empty selection.
  const counted = page.waitForResponse(response => new URL(response.url()).pathname === '/web/attention/count');
  await page.goto(fixtures.urls.busy + '/');
  await counted;
  await expect(page.getByRole('list', { name: 'What needs you' })).toBeVisible();
  const pill = page.locator('#attention-pill');
  await expect(pill).toBeVisible();
  await expect(pill).toHaveAttribute('data-count', '2');
  await page.waitForLoadState('networkidle');
  const names = await page.locator('[aria-label="What needs you"], [aria-label="What needs you"] .ui-alert, #attention-pill').evaluateAll(els =>
    els.flatMap(el => ['', '::before', '::after'].map(pseudo => getComputedStyle(el, pseudo || null).animationName)));
  // One panel, two rows and the pill, each checked on the element and both pseudo-elements.
  expect(names).toHaveLength(4 * 3);
  expect(names.every(name => name === 'none')).toBe(true);
});

// ---- Containers list on the busy inventory ----

const chip = (page, name) => page.locator('.ui-chip').filter({ hasText: name });
const rowFor = (page, name) => page.locator(`#containers-body [data-inventory-row][data-name="${name}"]`);
// The line opens in place; what it opens links to the container's page.
const openRow = async (page, name) => {
  const line = rowFor(page, name).locator('.ui-opens-row');
  await line.click();
  await expect(line).toHaveAttribute('aria-expanded', 'true');
};
// Groups with nothing wrong start closed; open them all to read their rows.
async function openGroups(page) {
  await expect(page.locator('#containers-body [data-inventory-row]').first()).toBeAttached();
  const closed = page.locator('#containers-body [data-ctr-open][aria-expanded="false"]');
  while (await closed.count()) await closed.first().click();
}

test('containers: groups with a problem come first and open, each state is said once, with the raw status behind the line', async ({ page }) => {
  await page.goto(fixtures.urls.busy + '/containers');
  await expect(chip(page, 'All').locator('.ui-chip-count')).toHaveText('13');
  // A group holding something wrong or unknown is open; every other one starts closed.
  const groups = await page.locator('#containers-body [data-ctr-list] > li:has([data-ctr-open])').evaluateAll(els => els.map(el => ({
    open: el.querySelector('[data-ctr-open]').getAttribute('aria-expanded') === 'true',
    bad: !!el.querySelector('ul .ui-mark-wrong, ul .ui-mark-unknown'),
  })));
  expect(groups.some(g => g.bad)).toBe(true);
  for (const group of groups) if (group.bad) expect(group.open).toBe(true);
  // What is of no stack or project stands in the list itself, under Other tools, without a group to open.
  await expect(page.locator('#containers-body [data-ctr-list] > li[data-inventory-row][data-name="worker"]')).toBeVisible();
  await openGroups(page);
  const expected = {
    prometheus: ['killed', 'Exited (137) 18 minutes ago'],
    loki: ['unhealthy', 'Up 3 days (unhealthy)'],
    sonarr: ['restarting', 'Restarting (1) 5 seconds ago'],
    scratch: ['crashed', 'Dead'],
    // Its stop ended in a kill, so it is no problem here nor on the dashboard.
    jellyfin: ['stopped', 'Exited (137) 2 hours ago'],
    'adhoc-job': ['stopped', 'Exited (0) 4 hours ago'],
    grafana: ['Running', 'Up 3 days'],
    mystery: ['unknown', 'Exited'],
    edge: ['unknown', 'Engine did not report a state'],
  };
  for (const [name, [label, status]] of Object.entries(expected)) {
    const row = rowFor(page, name);
    if (label === 'Running') await expect(row.getByRole('img', { name: label })).toBeVisible();
    else await expect(row.locator('.ui-word')).toHaveText(label);
    await openRow(page, name);
    await expect(row.locator('dd').first()).toHaveText(status);
  }
  await expect(rowFor(page, 'prometheus').locator('.ui-mark')).toHaveClass(/ui-mark-wrong/);
  await expect(rowFor(page, 'edge').locator('.ui-mark')).toHaveClass(/ui-mark-unknown/);
  await expect(rowFor(page, 'grafana').locator('.ui-mark')).toHaveClass(/ui-mark-ok/);
});

test('containers: chips count and filter, unknown is its own chip, and the text filter combines with them', async ({ page }) => {
  await page.goto(fixtures.urls.busy + '/containers');
  await expect(chip(page, 'All').locator('.ui-chip-count')).toHaveText('13');
  for (const [name, n] of [['All', 13], ['Problems', 7], ['Stopped', 2], ['Unknown', 2]]) {
    await expect(chip(page, name).locator('.ui-chip-count')).toHaveText(String(n));
  }
  const visible = page.locator('#containers-body [data-inventory-row]:visible');
  await chip(page, 'Unknown').click();
  await expect(chip(page, 'Unknown')).toHaveAttribute('aria-pressed', 'true');
  await expect(visible).toHaveCount(2);
  await expect(page.locator('[data-inventory-summary]')).toHaveText('Showing 2 of 13');
  await chip(page, 'Problems').click();
  await expect(visible).toHaveCount(7);
  await page.getByRole('searchbox', { name: 'Search containers' }).fill('worker');
  await expect(visible).toHaveCount(1);
  await expect(visible.first()).toContainText('worker');
  await page.getByRole('searchbox', { name: 'Search containers' }).fill('media');
  // The text matches the stack's name too; the Problems chip keeps jellyfin (stopped) out.
  await expect(visible).toHaveCount(1);
  await expect(visible.first()).toContainText('sonarr');
  await chip(page, 'All').click();
  await expect(visible).toHaveCount(2);
});

test('containers: what the list leaves out is on the container page', async ({ page }) => {
  await page.goto(fixtures.urls.busy + '/containers');
  await openGroups(page);
  await openRow(page, 'loki');
  await rowFor(page, 'loki').getByRole('link', { name: 'loki', exact: true }).click();
  await expect(page.locator('#container-state')).toContainText('Unhealthy');
  await page.getByRole('button', { name: 'loki', exact: true }).click();
  await expect(page.locator('#container-details')).toContainText('ID');
  await page.goBack();
  await openGroups(page);
  await openRow(page, 'grafana');
  await rowFor(page, 'grafana').getByRole('link', { name: 'grafana', exact: true }).click();
  await expect(page.locator('#container-mark').getByRole('img', { name: 'Running' })).toBeVisible();
});

test('containers: the Live indicator follows the browser preference and Refresh works when it is off', async ({ page }) => {
  await page.goto(fixtures.urls.busy + '/containers');
  const live = page.locator('[data-live]');
  await expect(live).toContainText('Live · 5s');
  await page.evaluate(() => localStorage.setItem('brine-live-updates', JSON.stringify({ enabled: true, interval: 30 })));
  await page.reload();
  await expect(live).toContainText('Live · 30s');
  await page.evaluate(() => localStorage.setItem('brine-live-updates', JSON.stringify({ enabled: false, interval: 5 })));
  await page.reload();
  await expect(live).toContainText('Refresh');
  let reads = 0;
  page.on('request', r => { if (new URL(r.url()).pathname === '/web/containers') reads++; });
  await live.click();
  await expect.poll(() => reads).toBe(1);
});

test('containers: j/k and Enter work on the groups and rows, and clicking a row opens it in place', async ({ page }) => {
  await page.goto(fixtures.urls.busy + '/containers');
  await expect(chip(page, 'All').locator('.ui-chip-count')).toHaveText('13');
  await page.keyboard.press('j');
  const rows = page.locator('#containers-body [data-row]:visible');
  await expect(rows.first()).toHaveAttribute('aria-selected', 'true');
  await page.keyboard.press('j');
  await expect(rows.nth(1)).toHaveAttribute('aria-selected', 'true');
  await page.keyboard.press('Enter');
  await expect(page).toHaveURL(/\/containers\/[^/]+$/);
  // The page listens for keys once its scripts have run.
  await expect(page.locator('html')).toHaveAttribute('data-shell-ready', 'true');
  await page.keyboard.press('Escape');
  await expect(page).toHaveURL(fixtures.urls.busy + '/containers');
  await openGroups(page);
  await openRow(page, 'grafana');
  await expect(rowFor(page, 'grafana').getByRole('link', { name: 'grafana', exact: true })).toHaveAttribute('href', /\/containers\/a1111/);
  await expect(page).toHaveURL(fixtures.urls.busy + '/containers');
});

for (const colorScheme of ['light', 'dark']) {
  test(`containers on a phone show name, state and the logs of a broken one, with the rest one tap away: ${colorScheme}`, async ({ page }, testInfo) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await page.emulateMedia({ colorScheme });
    await page.goto(fixtures.urls.busy + '/containers');
    const card = rowFor(page, 'prometheus');
    await card.scrollIntoViewIfNeeded();
    await expect(card.locator('.ui-word')).toHaveText('killed');
    await expect(card.getByRole('link', { name: 'Logs for prometheus' })).toBeInViewport({ ratio: 1 });
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
    await page.screenshot({ path: testInfo.outputPath('containers-mobile.png'), fullPage: true });
    // One that is fine has no action until it is tapped.
    await openGroups(page);
    const fine = rowFor(page, 'grafana');
    await expect(fine.getByRole('link', { name: 'Logs for grafana' })).toBeHidden();
    await openRow(page, 'grafana');
    await expect(fine.getByRole('link', { name: 'Logs for grafana' })).toBeVisible();
    await openRow(page, 'prometheus');
    await card.getByRole('link', { name: 'prometheus', exact: true }).click();
    const actions = page.getByRole('group', { name: 'Container actions' });
    await expect(actions.getByRole('button', { name: 'Start', exact: true })).toBeInViewport({ ratio: 1 });
  });
}

test('containers: loading, empty and error states keep their messages in both themes', async ({ page }) => {
  for (const colorScheme of ['light', 'dark']) {
    await page.emulateMedia({ colorScheme });
    await page.route('**/web/containers', route => route.fulfill({ status: 503 }));
    await page.goto(fixtures.urls.busy + '/containers');
    await expect(page.locator('#containers-body').getByRole('alert')).toContainText('Containers not readable');
    await expect(page.locator('#containers-body .ui-alert-unknown .ui-mark-unknown')).toBeVisible();
    await expect(page.getByRole('searchbox', { name: 'Search containers' })).toBeHidden();
    await page.unroute('**/web/containers');
  }
  await page.goto(fixtures.urls.unavailable + '/containers');
  await expect(page.locator('#containers-body').getByRole('alert')).toContainText('Containers not readable');
});

// ---- Container detail ----

test('container detail: crumbs, state, visible actions and the facts behind the name', async ({ page }) => {
  await page.goto(fixtures.urls.busy + '/containers/b2000000000000000000000000000000');
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('prometheus');
  const crumbs = page.getByRole('navigation', { name: 'Breadcrumb' });
  await expect(crumbs.getByRole('link', { name: 'Containers' })).toHaveAttribute('href', '/containers');
  await expect(crumbs.locator('[aria-current="page"]')).toHaveText('prometheus');
  await expect(page.locator('#container-state')).toContainText('Killed');
  await expect(page.locator('#container-mark .ui-mark')).toHaveClass(/ui-mark-wrong/);
  await expect(page.locator('#container-status')).toHaveText('Exited (137) 18 minutes ago');
  const actions = page.getByRole('group', { name: 'Container actions' });
  for (const name of ['Start', 'Emergency stop', 'Restart']) await expect(actions.getByRole('button', { name, exact: true })).toBeVisible();
  await expect(page.locator('main').getByRole('link', { name: 'observability', exact: true })).toHaveAttribute('href', stackPath('observability'));
  const toggle = page.getByRole('heading', { level: 1 }).getByRole('button', { name: 'prometheus' });
  await expect(toggle).toHaveAttribute('aria-expanded', 'false');
  await expect(page.locator('#container-details')).toBeHidden();
  await toggle.click();
  await expect(toggle).toHaveAttribute('aria-expanded', 'true');
  await expect(page.locator('#container-details')).toContainText('b2000000000000000000000000000000');
  await expect(page.locator('#container-details')).toContainText('example/prometheus:1');
});

for (const colorScheme of ['light', 'dark']) {
  test(`container detail on a phone keeps lifecycle actions and logs usable: ${colorScheme}`, async ({ page }, testInfo) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await page.emulateMedia({ colorScheme });
    await page.goto(fixtures.urls.busy + '/containers/a1000000000000000000000000000000');
    const actions = page.getByRole('group', { name: 'Container actions' });
    for (const button of await actions.getByRole('button').all()) await expect(button).toBeInViewport({ ratio: 1 });
    await expect(page.getByRole('region', { name: 'Logs', exact: true })).toBeVisible();
    await expect(page.getByRole('searchbox', { name: 'Filter logs' })).toBeVisible();
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
    await page.screenshot({ path: testInfo.outputPath('container-mobile.png'), fullPage: true });
  });
}
