const { test, expect } = require('@playwright/test');
const baseURL = process.env.BRINE_FIXTURE_BASE_URL;

test('stack inventory loading, empty, network failure and retry', async ({ page }) => {
  let release;
  const pending = new Promise(resolve => { release = resolve; });
  let requests = 0;
  await page.route('**/web/stacks', async route => {
    if (++requests === 1) { await pending; return route.continue(); }
    if (requests === 2) return route.abort();
    return route.continue();
  });
  await page.goto(new URL('/stacks', baseURL).href);
  const inventory = page.locator('#stack-inventory');
  await expect(inventory.getByRole('status')).toHaveText('Loading stacks…');
  release();
  await expect(inventory.getByRole('button', { name: 'Deploy' })).toHaveCount(0);
  await expect(inventory.getByRole('link', { name: 'Review' }).first()).toBeVisible();
  await page.evaluate(() => htmx.trigger('#stack-inventory', 'refresh-stacks'));
  await expect(inventory.getByRole('alert')).toContainText('Inventory is unavailable');
  await inventory.getByRole('button', { name: 'Retry' }).click();
  await expect(inventory.getByRole('link', { name: 'Review' }).first()).toBeVisible();
});

test('stack HTTP failure and retry supersede an in-flight poll', async ({ page }) => {
  let requests = 0, releasePoll, pollStarted;
  const pending = new Promise(resolve => { releasePoll = resolve; });
  const started = new Promise(resolve => { pollStarted = resolve; });
  await page.route('**/web/stacks', async route => {
    if (++requests === 1) return route.fulfill({ status: 503 });
    if (requests === 2) { pollStarted(); await pending; return route.fulfill({ status: 503 }).catch(() => {}); }
    return route.continue();
  });
  await page.goto(new URL('/stacks', baseURL).href);
  const inventory = page.locator('#stack-inventory');
  await expect(inventory.getByRole('button', { name: 'Retry' })).toBeVisible();
  await page.evaluate(() => htmx.trigger('#stack-inventory', 'refresh-stacks'));
  await started;
  await inventory.getByRole('button', { name: 'Retry' }).click();
  releasePoll();
  await expect(inventory.getByRole('link', { name: 'Review' }).first()).toBeVisible();
  await expect(inventory).not.toContainText('Inventory is unavailable');
});

test('empty inventory and successful deletion refresh count and empty state', async ({ page }) => {
  let requests = 0;
  await page.route('**/web/stacks', route => ++requests === 1 ? route.continue() : route.fulfill({status: 200, contentType: 'text/html', body: '<div>0 TOTAL</div><p>No stacks yet</p>'}));
  await page.route('**/api/stacks/*', route => route.fulfill({status: 204}));
  await page.goto(new URL('/stacks', baseURL).href);
  const inventory = page.locator('#stack-inventory');
  await inventory.getByRole('button', { name: 'Delete' }).first().click();
  await page.locator('#modal-confirm-btn').click();
  await expect(inventory).toContainText('0 TOTAL');
  await expect(inventory).toContainText('No stacks yet');
  // The row that had the focus is gone; the focus stays in the page.
  await expect(page.locator('#main-content')).toBeFocused();
});

test('slow inventory response survives automatic polling ticks', async ({ page }) => {
  test.setTimeout(20000);
  let release, requests = 0;
  const pending = new Promise(resolve => { release = resolve; });
  await page.route('**/web/stacks', async route => {
    requests++;
    if (requests === 1) await pending;
    await route.continue().catch(() => {});
  });
  await page.goto(new URL('/stacks', baseURL).href);
  await page.waitForTimeout(5600);
  expect(requests).toBe(1);
  release();
  await expect(page.locator('#stack-inventory').getByRole('link', { name: 'Review' }).first()).toBeVisible();
});

test('deletion locks actions and supersedes a stale inventory request', async ({ page }) => {
  let releaseDelete, releasePoll, startedPoll, requests = 0, deletes = 0;
  const deletion = new Promise(resolve => { releaseDelete = resolve; });
  const poll = new Promise(resolve => { releasePoll = resolve; });
  const started = new Promise(resolve => { startedPoll = resolve; });
  await page.route('**/web/stacks', async route => {
    const request = ++requests;
    if (request === 2) { startedPoll(); await poll; return route.continue().catch(() => {}); }
    if (request >= 3) return route.fulfill({ status: 200, contentType: 'text/html', body: '<p>No stacks yet</p>' });
    return route.continue();
  });
  await page.route('**/api/stacks/*', async route => { deletes++; await deletion; await route.fulfill({status: 204}); });
  await page.goto(new URL('/stacks', baseURL).href);
  const inventory = page.locator('#stack-inventory');
  const deleteButton = inventory.locator('[data-stack-action="delete"]').first();
  await expect(deleteButton).toBeVisible();
  const name = await deleteButton.getAttribute('data-stack-name');
  await deleteButton.click();
  await page.locator('#modal-confirm-btn').click();
  await expect(deleteButton).toHaveText('Deleting');
  await page.evaluate(() => htmx.trigger('#stack-inventory', 'refresh-stacks'));
  await started;
  await page.evaluate(name => deleteStack(name, true), name);
  expect(deletes).toBe(1);
  releaseDelete();
  await expect(inventory).toContainText('No stacks yet');
  releasePoll();
  await expect(inventory).not.toContainText('Deleting');
});

test('inventory refresh preserves focus on the same stack control', async ({ page }) => {
  await page.goto(new URL('/stacks', baseURL).href);
  const inventory = page.locator('#stack-inventory');
  const row = inventory.locator('tbody tr').first();
  await expect(row.getByRole('link', { name: 'Edit' })).toBeVisible();
  const ids = await inventory.locator('[id]').evaluateAll(elements => elements.map(element => element.id));
  expect(new Set(ids).size).toBe(ids.length);

  for (const control of [row.locator('.ui-cell-name a'), row.getByRole('link', { name: 'Edit' }), row.getByRole('link', { name: 'Review' }), row.getByRole('button', { name: 'Delete' })]) {
    await control.focus();
    await expect(control).toBeFocused();
    await control.evaluate(element => element.dataset.beforeRefresh = 'yes');
    await page.evaluate(() => htmx.trigger('#stack-inventory', 'refresh-stacks'));
    await expect(control).not.toHaveAttribute('data-before-refresh', 'yes');
    await expect(control).toBeFocused();
  }
});

test('the stack list does not poll under a dialog, so closing it returns focus', async ({ page }) => {
  let requests = 0;
  page.on('request', r => { if (r.url().endsWith('/web/stacks')) requests++; });
  await page.goto(new URL('/stacks', baseURL).href);
  const del = page.locator('#stack-inventory-delete-homepage');
  await del.focus();
  await page.keyboard.press('Enter');
  await expect(page.locator('#confirm-modal')).toBeVisible();
  const before = requests;
  await page.waitForTimeout(5500);
  expect(requests).toBe(before);
  await page.keyboard.press('Escape');
  await expect(del).toBeFocused();
  await expect.poll(() => requests, { timeout: 8000 }).toBeGreaterThan(before);
});

test('the stack list follows Live Updates: its interval, and no polling when off', async ({ page }) => {
  let requests = 0;
  page.on('request', r => { if (r.url().endsWith('/web/stacks')) requests++; });
  await page.addInitScript(() => localStorage.setItem('brine-live-updates', JSON.stringify({ enabled: false, interval: 5 })));
  await page.goto(new URL('/stacks', baseURL).href);
  await expect(page.locator('#stack-inventory tbody tr').first()).toBeVisible();
  await page.waitForTimeout(5500);
  expect(requests).toBe(1);
  await page.locator('#stack-refresh').click();
  await expect.poll(() => requests).toBe(2);
  await page.evaluate(() => localStorage.setItem('brine-live-updates', JSON.stringify({ enabled: true, interval: 10 })));
  await page.waitForTimeout(6000);
  expect(requests).toBe(2);
  await expect.poll(() => requests, { timeout: 10000 }).toBe(3);
});
