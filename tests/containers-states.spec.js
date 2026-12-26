const { test, expect } = require('@playwright/test');
const baseURL = process.env.BRINE_FIXTURE_BASE_URL;

// Groups with nothing wrong start closed; open them all to read their rows.
async function openGroups(page) {
  await expect(page.locator('#containers-body [data-inventory-row]').first()).toBeAttached();
  const closed = page.locator('#containers-body [data-ctr-open][aria-expanded="false"]');
  while (await closed.count()) await closed.first().click();
}
const rows = page => page.locator('#containers-body [data-inventory-row]');
// The line opens in place; what it opens links to the container's page.
async function openRow(page, name) {
  const row = page.locator(`#containers-body [data-inventory-row][data-name="${name}"]`);
  await row.locator('.ui-opens-row').click();
  return row.getByRole('link', { name, exact: true });
}
const containerPage = '/containers/grafana';

test('the populated Containers inventory is named from its heading', async ({ page }) => {
  await page.goto(new URL('/containers', baseURL).href);
  await expect(page.getByRole('heading', { name: 'Containers', exact: true })).toBeVisible();
  await openGroups(page);
  const region = page.getByRole('region', { name: 'Containers' });
  await expect(region.locator('[data-name="grafana"]')).toBeVisible();
  await expect(await openRow(page, 'grafana')).toBeVisible();
});

test('the list offers no lifecycle actions; a row leads to the page that has them', async ({ page }) => {
  await page.goto(new URL('/containers', baseURL).href);
  await openGroups(page);
  await expect(page.locator('#containers-body [hx-post]')).toHaveCount(0);
  await expect(page.locator('#containers-body').getByRole('button', { name: /^(stop|start|restart)/i })).toHaveCount(0);
  await (await openRow(page, 'grafana')).click();
  const actions = page.getByRole('group', { name: 'Container actions' });
  for (const name of ['Start', 'Emergency stop', 'Restart']) await expect(actions.getByRole('button', { name, exact: true })).toBeVisible();
});

test('container detail keeps its facts and log controls usable on mobile', async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 700 });
  await page.goto(new URL(containerPage, baseURL).href);
  await page.getByRole('heading', { level: 1 }).getByRole('button').click();
  await expect(page.getByRole('heading', { name: 'Labels' })).toBeVisible();
  await expect(page.getByText('dill.stack', { exact: true })).toBeVisible();
  await expect(page.getByRole('searchbox', { name: 'Filter logs' })).toBeVisible();
  await page.getByRole('button', { name: 'Options' }).click();
  await expect(page.getByRole('button', { name: 'Reload' })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Start', exact: true })).toBeInViewport({ ratio: 1 });
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(320);
});

test('container inventory loading, empty, request failure and retry', async ({ page }) => {
  let release;
  const pending = new Promise(resolve => { release = resolve; });
  let requests = 0;
  await page.route('**/web/containers', async route => {
    if (++requests === 1) {
      await pending;
      return route.fulfill({ status: 200, contentType: 'text/html', body: '<p>No containers</p>' });
    }
    if (requests === 2) return route.abort();
    return route.continue();
  });
  await page.goto(new URL('/containers', baseURL).href);
  await expect(page.locator('#containers-body').getByRole('status')).toHaveText('Loading containers');
  release();
  await expect(page.locator('#containers-body')).toContainText('No containers');
  await expect(page.locator('#containers-body').getByRole('alert')).toContainText('Containers not readable', { timeout: 8000 });
  await page.locator('#containers-body').getByRole('button', { name: 'Retry' }).click();
  await expect(rows(page).first()).toBeAttached();
});

test('container inventory HTTP failure offers retry', async ({ page }) => {
  let requests = 0;
  await page.route('**/web/containers', route => ++requests === 1 ? route.fulfill({ status: 503 }) : route.continue());
  await page.goto(new URL('/containers', baseURL).href);
  await expect(page.locator('#containers-body').getByRole('alert')).toContainText('Containers not readable');
  await page.locator('#containers-body').getByRole('button', { name: 'Retry' }).click();
  await expect(rows(page).first()).toBeAttached();
});

test('a failed container action is reported as unconfirmed', async ({ page }) => {
  await page.route('**/web/containers/*/stop*', route => route.fulfill({ status: 503 }));
  await page.goto(new URL(containerPage, baseURL).href);
  const stop = page.getByRole('button', { name: 'Emergency stop', exact: true });
  await stop.click();
  await page.locator('#confirm-modal').getByRole('button', { name: 'Emergency stop' }).click();
  await expect(page.locator('#container-detail-uncertain')).toBeVisible();
  await expect(page.locator('#container-detail-uncertain')).toContainText('Not confirmed');
  await expect(stop).toBeVisible();
});

test('a refused container action is not also reported as unconfirmed', async ({ page }) => {
  await page.route('**/web/containers/*/stop*', route => route.fulfill({ status: 409, contentType: 'text/plain', body: 'Request 1234 on this stack has no final answer yet. Nothing was sent.' }));
  await page.goto(new URL(containerPage, baseURL).href);
  const stop = page.getByRole('button', { name: 'Emergency stop', exact: true });
  await stop.evaluate(button => {
    window.actionFinished = new Promise(resolve => {
      button.addEventListener('htmx:afterRequest', event => resolve(event.detail.xhr.status), { once: true });
    });
  });
  await stop.click();
  await page.locator('#confirm-modal').getByRole('button', { name: 'Emergency stop' }).click();
  expect(await page.evaluate(() => window.actionFinished)).toBe(409);
  await page.waitForTimeout(200);
  await expect(page.locator('#container-detail-uncertain')).toBeHidden();
});

test('a lost action response stays unconfirmed, with a way to read the container again', async ({ page }, testInfo) => {
  await page.setViewportSize({ width: 390, height: 850 });
  let requests = 0;
  await page.route('**/web/containers/*/stop*', route => { requests++; return route.abort(); });
  await page.goto(new URL(containerPage, baseURL).href);
  await page.getByRole('button', { name: 'Emergency stop', exact: true }).click();
  const ask = page.locator('#confirm-modal');
  await expect(ask).toContainText('without Dill');
  await ask.getByRole('button', { name: 'Cancel' }).click();
  await expect(ask).toBeHidden();
  expect(requests).toBe(0);
  await page.getByRole('button', { name: 'Emergency stop', exact: true }).click();
  await page.locator('#confirm-modal').getByRole('button', { name: 'Emergency stop' }).click();
  const warning = page.locator('#container-detail-uncertain');
  await expect(warning).toBeVisible();
  await warning.getByRole('button', { name: 'Not confirmed' }).click();
  await expect(warning).toContainText('may be out of date');
  const reload = warning.getByRole('link', { name: 'Reload' });
  await reload.focus();
  await expect(reload).toBeFocused();
  await page.screenshot({ path: testInfo.outputPath('container-uncertain.png') });
  expect(requests).toBe(1);
});

test('mobile container rows keep name and state, and offer the logs once tapped', async ({ page }, testInfo) => {
  await page.setViewportSize({ width: 320, height: 850 });
  await page.goto(new URL('/containers', baseURL).href);
  await openGroups(page);
  const row = rows(page).first();
  await expect(row.locator('.ui-lines-says b')).toBeVisible();
  await expect(row.locator('.ui-mark')).toBeVisible();
  await expect(row.locator('.ui-lines-acts a')).toBeHidden();
  await row.locator('.ui-opens-row').click();
  await expect(row.locator('.ui-lines-acts a')).toBeVisible();
  await page.screenshot({ path: testInfo.outputPath('container-rows.png') });
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
});

test('retry supersedes an in-flight poll instead of letting an older failure replace inventory', async ({ page }) => {
  let requests = 0;
  let releasePoll;
  let pollStarted;
  const pending = new Promise(resolve => { releasePoll = resolve; });
  const started = new Promise(resolve => { pollStarted = resolve; });
  await page.route('**/web/containers', async route => {
    const request = ++requests;
    if (request === 1) return route.fulfill({ status: 503 });
    if (request === 2) {
      pollStarted();
      await pending;
      return route.fulfill({ status: 503 }).catch(() => {});
    }
    return route.continue();
  });
  await page.goto(new URL('/containers', baseURL).href);
  const body = page.locator('#containers-body');
  await expect(body.getByRole('button', { name: 'Retry' })).toBeVisible();
  await body.evaluate(element => {
    window.pollAborted = new Promise(resolve => {
      element.addEventListener('htmx:beforeRequest', event => {
        if (event.detail.elt === element) event.detail.xhr.addEventListener('abort', () => resolve(true), { once: true });
      }, { once: true });
    });
  });
  await started;
  await body.getByRole('button', { name: 'Retry' }).click();
  expect(await page.evaluate(() => window.pollAborted)).toBe(true);
  releasePoll();
  await expect(rows(page).first()).toBeAttached();
  await expect(body).not.toContainText('Containers not readable');
});

test('a group opened or closed by the reader stays so across reads, by keyboard too', async ({ page }) => {
  await page.goto(new URL('/containers', baseURL).href);
  const chevron = page.locator('#containers-body [data-ctr-open]').first();
  await expect(chevron).toHaveAttribute('aria-expanded', 'false');
  await chevron.focus();
  await page.keyboard.press('Enter');
  await expect(chevron).toHaveAttribute('aria-expanded', 'true');
  await chevron.evaluate(button => button.blur());
  await page.evaluate(() => htmx.ajax('GET', '/web/containers', { target: '#containers-body', swap: 'innerHTML' }));
  await page.waitForLoadState('networkidle');
  await expect(chevron).toHaveAttribute('aria-expanded', 'true');
  await expect(page.locator('#containers-body [data-ctr-list] > li > ul').first()).toBeVisible();
});
