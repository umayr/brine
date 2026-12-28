const { test, expect } = require('@playwright/test');
const { stackPath, webStackPath } = require('./helpers/stack.cjs');
const baseURL = process.env.BRINE_FIXTURE_BASE_URL;
// The fixture whose engine cannot be read: its agent cannot list any stack's containers.
const downURL = process.env.BRINE_DOWN_FIXTURE_BASE_URL;
const endpoint = `**${webStackPath('observability')}/containers`;

// Swapped HTML is visible before HTMX's settle tasks install its handlers.
// Register before navigation so even the first fast fixture response is tracked.
// Mark the actual retry node, not a global flag that could outlive a later swap.
test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => {
    document.addEventListener('htmx:afterSettle', event => {
      if (event.target.id !== 'stack-containers') return;
      const retry = event.target.querySelector('#stack-containers-retry');
      if (retry) retry.dataset.inventorySettled = 'true';
    });
  });
});

async function settledRetry(inventory) {
  const retry = inventory.getByRole('button', { name: 'Retry reading the containers' });
  await expect(retry).toHaveAttribute('data-inventory-settled', 'true');
  return retry;
}

// Every stack is unavailable in the down fixture. Failure cases below
// use the actual route/partial for errors and intercept successful recovery.
const empty = '<p class="ui-none">No containers</p>';
const populated = '<ul class="stack-rows"><li class="stack-row" data-row>recovered-web running</li></ul>';
const containers = page => page.locator('#stack-containers').getByRole('list', { name: 'Containers', exact: true });

test('the stack Overview has a named list of containers, each with its state in words', async ({ page }) => {
  await page.goto(new URL(stackPath('homepage'), baseURL).href);
  const row = containers(page).locator('#container-homepage');
  await expect(row.getByRole('button', { name: /^homepage/, expanded: false })).toBeVisible();
  await expect(row.getByRole('img', { name: 'Running' })).toBeVisible();
});

for (const [action, stack, target] of [['Stop', 'homepage', 'homepage'], ['Start', 'media', 'jellyfin']]) {
  test(`the stack Overview ${action} button names its target`, async ({ page }) => {
    await page.goto(new URL(stackPath(stack), baseURL).href);
    await expect(containers(page).getByRole('button', { name: `${action} ${target}`, exact: true })).toBeVisible();
  });
}

test('a crashed container says so, and its last log lines are read once it is opened', async ({ page }) => {
  const reads = [];
  page.on('request', request => { if (request.url().includes('/logs?follow=0')) reads.push(request.url()); });
  await page.goto(new URL(stackPath('sandbox'), process.env.BRINE_BIG_FIXTURE_BASE_URL).href);
  const row = containers(page).locator('.stack-row-wrong');
  await expect(row.locator('.ui-word-wrong')).toHaveText(/^crashed .+ ago$/);
  await expect(row.getByRole('button', { name: /^Restart / })).toBeVisible();
  expect(reads).toEqual([]);
  await row.locator('.ui-opens-row').focus();
  await page.keyboard.press('Enter');
  await expect(row.getByText('Exit 1.', { exact: true })).toBeVisible();
  await expect(row.locator('.stack-row-log')).toHaveText('service started\nready');
  expect(reads).toHaveLength(1);
  // A later read of the containers keeps it open and does not read the log again.
  await page.locator('#stack-containers-refresh').click();
  await expect(row.locator('.stack-row-log')).toBeVisible();
  expect(reads).toHaveLength(1);
});

test('on a phone a broken row offers its logs, and restarting waits for the opened row', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(new URL(stackPath('sandbox'), process.env.BRINE_BIG_FIXTURE_BASE_URL).href);
  const row = containers(page).locator('.stack-row-wrong');
  await expect(row.getByRole('link', { name: /^Logs of / })).toBeVisible();
  await expect(row.getByRole('button', { name: /^Restart / })).toBeHidden();
  await row.locator('.ui-opens-row').click();
  await expect(row.getByRole('button', { name: /^Restart / })).toBeVisible();
  await expect(row.getByRole('link', { name: /^Logs of / })).toBeVisible();
});

test('unavailable stack inventory has bounded keyboard retry and can recover to confirmed empty', async ({ page }) => {
  let requests = 0;
  let release;
  const pending = new Promise(resolve => { release = resolve; });
  await page.route(endpoint, async route => {
    requests++;
    if (requests === 1) return route.continue();
    await pending;
    return route.fulfill({ contentType: 'text/html', body: empty });
  });
  await page.goto(new URL(stackPath('observability'), downURL).href);
  const inventory = page.locator('#stack-containers');
  await expect(inventory.getByRole('alert').getByRole('button', { name: 'Containers not readable', expanded: false })).toBeVisible();
  await expect(inventory).not.toContainText('No containers');
  await expect(inventory).not.toContainText('/nonexistent-brine-fixture-dill');
  await expect(inventory).not.toContainText('lifecycle requires an explicit local engine endpoint');
  const retry = await settledRetry(inventory);
  await expect(retry).toHaveAttribute('hx-request', '{"timeout":10000}');
  await retry.focus();
  await expect(retry).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(retry).toBeDisabled();
  await page.keyboard.press('Enter');
  expect(requests).toBe(2);
  release();
  await expect(inventory).toContainText('No containers');
  await expect(inventory.getByRole('alert')).toHaveCount(0);
  await expect(inventory.getByRole('button', { name: 'Retry reading the containers' })).toHaveCount(0);
});

test('a timed-out retry becomes usable again without claiming the stack is empty', async ({ page }) => {
  let requests = 0;
  let recovered = false;
  let release;
  const pending = new Promise(resolve => { release = resolve; });
  await page.route(endpoint, async route => {
    const request = ++requests;
    if (request === 1) return route.continue();
    if (request === 2) {
      await pending;
      return route.fulfill({ contentType: 'text/html', body: populated }).catch(() => {});
    }
    return recovered ? route.fulfill({ contentType: 'text/html', body: populated }) : route.continue();
  });
  await page.goto(new URL(stackPath('observability'), downURL).href);
  const inventory = page.locator('#stack-containers');
  const retry = await settledRetry(inventory);
  await expect(retry).toBeEnabled();
  await page.evaluate(() => {
    window.inventoryTimedOut = false;
    document.body.addEventListener('htmx:timeout', () => { window.inventoryTimedOut = true; }, { once: true });
  });
  await retry.click();
  await expect(retry).toBeDisabled();
  try {
    // Exercise the production ten-second bound, not a shortened test override.
    await expect.poll(() => page.evaluate(() => window.inventoryTimedOut), { timeout: 12000 }).toBe(true);
    await expect(retry).toBeEnabled();
    await expect(inventory.getByRole('alert')).toContainText('Containers not readable');
    await expect(inventory).not.toContainText('No containers');
    recovered = true;
    await settledRetry(inventory);
    await retry.click();
    await expect(inventory).toContainText('recovered-web');
  } finally {
    release();
  }
});

test('stack inventory refresh and polling retain an honest failure and recover to populated', async ({ page }) => {
  let mode = 'unavailable';
  let requests = 0;
  await page.route(endpoint, route => {
    requests++;
    return mode === 'unavailable' ? route.continue() : route.fulfill({ contentType: 'text/html', body: populated });
  });
  await page.goto(new URL(stackPath('observability'), downURL).href);
  const inventory = page.locator('#stack-containers');
  await expect(inventory.getByRole('alert')).toContainText('Containers not readable');
  // The existing five-second HTMX poll must still work after an error swap.
  await expect.poll(() => requests, { timeout: 8000 }).toBeGreaterThanOrEqual(2);
  await expect(inventory.getByRole('alert')).toBeVisible();
  await expect(inventory).not.toContainText('No containers');
  mode = 'populated';
  await page.locator('#stack-containers-refresh').click();
  await expect(inventory).toContainText('recovered-web');
  await expect(inventory).toContainText('running');
  await expect(inventory.getByRole('alert')).toHaveCount(0);
  // A later source/target failure must not regress back to empty success.
  mode = 'unavailable';
  await page.locator('#stack-containers-refresh').click();
  await expect(inventory.getByRole('alert')).toContainText('Containers not readable');
  await expect(inventory).not.toContainText('No containers');
  mode = 'populated';
  await (await settledRetry(inventory)).click();
  await expect(inventory).toContainText('recovered-web');
});

// HTMX parses a reply that begins with a template into the head and drops it,
// which left the mark, the alerts and the Logs picker as the page was drawn.
test('a read of the containers brings the head and the Logs picker up to date', async ({ page }) => {
  await page.goto(new URL(stackPath('homepage'), baseURL).href);
  await expect(containers(page)).toBeVisible();
  const options = page.locator('#stack-logs-container option');
  const count = await options.count();
  expect(count).toBeGreaterThan(0);
  await page.locator('#stack-logs-container').evaluate(picker => picker.replaceChildren());
  await page.locator('#stack-containers-refresh').click();
  await expect(options).toHaveCount(count);
});
