const { test, expect } = require('@playwright/test');
const { apiStackPath, stackPath } = require('./helpers/stack.cjs');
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
  await expect(inventory.getByRole('status')).toHaveText('Loading stacks');
  release();
  await expect(inventory.getByRole('button')).toHaveText(['Name', 'Address', 'Deployed']);
  await expect(inventory.locator('[data-stack] a').first()).toBeVisible();
  await page.evaluate(() => htmx.trigger('#stack-inventory', 'refresh-stacks'));
  const alert = page.locator('#stack-region-error').getByRole('alert');
  await expect(alert).toContainText('Stacks not readable');
  // What was read before stays, marked as old.
  await expect(inventory).toHaveAttribute('data-stale', '');
  await expect(inventory.locator('[data-stack] a').first()).toBeVisible();
  await alert.getByRole('button', { name: 'Retry' }).click();
  await expect(alert).toHaveCount(0);
  await expect(inventory).not.toHaveAttribute('data-stale', '');
  await expect(inventory.locator('[data-stack] a').first()).toBeVisible();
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
  const retry = page.locator('#stack-region-error').getByRole('button', { name: 'Retry' });
  await expect(retry).toBeVisible();
  await expect(inventory.locator('.ui-lines-wait')).toHaveCount(0);
  await page.evaluate(() => htmx.trigger('#stack-inventory', 'refresh-stacks'));
  await started;
  await retry.click();
  releasePoll();
  await expect(inventory.locator('[data-stack] a').first()).toBeVisible();
  await expect(page.locator('#stack-region-error')).toBeEmpty();
});

test('a stack deleted from its page leaves a message and an empty list', async ({ page }) => {
  await page.route(`**${apiStackPath('homepage')}`, route => route.fulfill({ status: 204 }));
  await page.route('**/web/stacks', route => route.fulfill({ status: 200, contentType: 'text/html', body: '<div data-stack-empty><p>No stacks yet</p></div>' }));
  await page.goto(new URL(stackPath('homepage'), baseURL).href);
  await page.locator('#stack-delete-button').click();
  const ask = page.locator('#confirm-modal');
  await ask.getByRole('textbox').fill('homepage');
  await ask.getByRole('button', { name: 'Delete' }).click();
  await expect(page).toHaveURL(new URL('/stacks', baseURL).href);
  await expect(page.getByText('Deleted homepage')).toBeVisible();
  await expect(page.locator('#stack-inventory')).toContainText('No stacks yet');
  await expect(page.getByRole('textbox', { name: 'Filter stacks' })).toBeHidden();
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
  await expect(page.locator('#stack-inventory [data-stack] a').first()).toBeVisible();
});

test('inventory refresh preserves focus, and leaves an unchanged answer alone', async ({ page }) => {
  let changed = false, reads = 0;
  await page.route('**/web/stacks', async route => {
    const response = await route.fetch();
    reads++;
    await route.fulfill({ response, body: (await response.text()) + (changed ? `<!-- ${reads} -->` : '') });
  });
  await page.addInitScript(() => localStorage.setItem('brine-live-updates', JSON.stringify({ enabled: false, interval: 5 })));
  await page.goto(new URL('/stacks', baseURL).href);
  const inventory = page.locator('#stack-inventory');
  const open = inventory.locator('#stack-open-homepage');
  await expect(open).toBeVisible();
  const ids = await inventory.locator('[id]').evaluateAll(elements => elements.map(element => element.id));
  expect(new Set(ids).size).toBe(ids.length);
  const refresh = () => page.evaluate(() => htmx.trigger('#stack-inventory', 'refresh-stacks'));

  await open.focus();
  await open.evaluate(element => element.dataset.beforeRefresh = 'yes');
  const before = reads;
  await refresh();
  await expect.poll(() => reads).toBe(before + 1);
  await page.waitForTimeout(300);
  await expect(open).toHaveAttribute('data-before-refresh', 'yes');

  changed = true;
  for (const control of [open, inventory.locator('#sort-name')]) {
    await control.focus();
    await control.evaluate(element => element.dataset.beforeRefresh = 'yes');
    await refresh();
    await expect(control).not.toHaveAttribute('data-before-refresh', 'yes');
    await expect(control).toBeFocused();
  }
});

test('the stack list does not poll under a dialog, so closing it returns focus', async ({ page }) => {
  let requests = 0;
  page.on('request', r => { if (r.url().endsWith('/web/stacks')) requests++; });
  await page.goto(new URL('/stacks', baseURL).href);
  const open = page.locator('#stack-open-homepage');
  await open.focus();
  await page.evaluate(() => document.getElementById('keys-dialog').showModal());
  const before = requests;
  await page.waitForTimeout(5500);
  expect(requests).toBe(before);
  await page.keyboard.press('Escape');
  await expect(open).toBeFocused();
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
