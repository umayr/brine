const { test, expect } = require('@playwright/test');

const baseURL = process.env.BRINE_FIXTURE_BASE_URL;

test('the Images pull dialog skips its invisible backdrop in the tab order', async ({ page }) => {
  const pulls = [];
  await page.route('**/web/images/pull', route => {
    pulls.push(route.request().method());
    return route.abort();
  });
  await page.goto(new URL('/resources/images', baseURL).href);
  const opener = page.getByRole('button', { name: 'Pull image', exact: true });
  await opener.focus();
  await page.keyboard.press('Enter');
  const dialog = page.getByRole('dialog', { name: 'Pull image' });
  const reference = dialog.getByRole('textbox', { name: 'Image reference' });
  await expect(reference).toBeFocused();
  await page.keyboard.press('Tab');
  await expect(dialog.getByRole('button', { name: 'Cancel', exact: true })).toBeFocused();
  await page.keyboard.press('Tab');
  await expect(dialog.getByRole('button', { name: 'Pull', exact: true })).toBeFocused();
  await page.keyboard.press('Tab');
  expect(await dialog.evaluate(el => document.activeElement.closest('.ui-dialog-backdrop') !== null)).toBe(false);
  await page.keyboard.press('Escape');
  await expect(dialog).toBeHidden();
  await expect(opener).toBeFocused();
  expect(pulls).toEqual([]);
});

test('image inventory is a named list, each line a button that opens it', async ({ page }) => {
  await page.goto(new URL('/resources/images', baseURL).href);
  const line = page.getByRole('list', { name: 'Images' }).getByRole('button', { name: /^grafana\/grafana 11\.4/ });
  await expect(line).toHaveAttribute('aria-expanded', 'false');
  await line.press('Enter');
  await expect(line).toHaveAttribute('aria-expanded', 'true');
});

test('images inventory shows loading, empty and failed request states with retry', async ({ page }) => {
  let release;
  const pending = new Promise(resolve => { release = resolve; });
  let requests = 0;
  await page.route('**/web/images', async route => {
    requests++;
    if (requests === 1) {
      await pending;
      await route.fulfill({ status: 200, contentType: 'text/html', body: '<p>No images</p>' });
    } else if (requests === 2) {
      await route.abort();
    } else {
      await route.continue();
    }
  });
  await page.goto(new URL('/resources/images', baseURL).href);
  await expect(page.getByRole('status').filter({ hasText: 'Loading images' })).toBeVisible();
  release();
  await expect(page.locator('#images-body')).toContainText('No images');
  await page.evaluate(() => htmx.trigger('#images-body', 'inventory-refresh'));
  await expect(page.locator('#images-body').getByRole('alert')).toContainText('Images not readable');
  await page.getByRole('button', { name: 'Retry' }).click();
  await expect(page.locator('#images-body')).toContainText('grafana/grafana');
});

test('a removed image is said, and gone once the list is read again', async ({ page }) => {
  let releaseRefresh;
  const pending = new Promise(resolve => { releaseRefresh = resolve; });
  let requests = 0;
  await page.route('**/web/images', async route => {
    if (++requests === 1) return route.continue();
    await pending;
    await route.fulfill({ status: 200, contentType: 'text/html', body: '<p>No images</p>' });
  });
  await page.route('**/api/images/**', route => route.fulfill({ status: 204 }));
  await page.goto(new URL('/resources/images', baseURL).href);
  await expect(page.locator('#images-body')).toContainText('grafana/grafana');
  await page.getByRole('button', { name: 'Remove example/unused:1' }).click();
  await page.locator('#modal-confirm-btn').click();
  await expect(page.getByText('Image removed')).toBeVisible();
  releaseRefresh();
  await expect(page.locator('#images-body')).toContainText('No images');
});

for (const failure of ['network', 'http']) {
  test(`an image removal with no answer is said as not confirmed, and the list is read again: ${failure}`, async ({ page }, testInfo) => {
    await page.setViewportSize({ width: 390, height: 850 });
    let deletes = 0, inventories = 0;
    await page.route('**/api/images/**', route => {
      deletes++;
      return failure === 'network' ? route.abort() : route.fulfill({ status: 503 });
    });
    await page.route('**/web/images', route => { inventories++; return route.continue(); });
    await page.goto(new URL('/resources/images', baseURL).href);
    const body = page.locator('#images-body');
    await expect(body).toContainText('grafana/grafana');
    await body.locator('[data-name="example/unused:1"] .ui-opens-row').click();
    await body.getByRole('button', { name: /^Remove / }).click();
    await page.locator('#modal-confirm-btn').click();
    const warning = page.locator('#host-action-notice');
    await expect(warning).toBeVisible();
    await expect(warning).toContainText('Not confirmed');
    await expect(warning).toContainText('The result is unknown');
    await page.screenshot({ path: testInfo.outputPath('uncertain-removal.png') });
    await expect.poll(() => inventories).toBe(2);
    await expect(warning).toBeVisible();
    expect(deletes).toBe(1);
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
  });
}

test('a mobile image line names what Remove removes, without scrolling sideways', async ({ page }, testInfo) => {
  await page.setViewportSize({ width: 320, height: 850 });
  await page.goto(new URL('/resources/images', baseURL).href);
  const row = page.locator('#images-body [data-name="example/unused:1"]');
  await expect(row).toBeVisible();
  await row.locator('.ui-opens-row').click();
  const button = row.getByRole('button', { name: 'Remove example/unused:1' });
  await button.focus();
  await expect(button).toBeFocused();
  await expect.poll(async () => {
    const box = await button.boundingBox();
    return box.x >= 0 && box.x + box.width <= 320;
  }).toBe(true);
  await page.screenshot({ path: testInfo.outputPath('image-actions.png') });
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
});

test('HTTP inventory error offers retry', async ({ page }) => {
  let requests = 0;
  await page.route('**/web/images', route => {
    if (++requests === 1) return route.fulfill({ status: 503, body: 'unavailable' });
    return route.continue();
  });
  await page.goto(new URL('/resources/images', baseURL).href);
  await expect(page.locator('#images-body').getByRole('alert')).toContainText('Images not readable');
  await page.locator('#images-body').getByRole('button', { name: 'Retry' }).click();
  await expect(page.locator('#images-body')).toContainText('grafana/grafana');
});

test('Retry supersedes an older in-flight image inventory request', async ({ page }) => {
  let requests = 0;
  let release;
  let markStarted;
  const pending = new Promise(resolve => { release = resolve; });
  const started = new Promise(resolve => { markStarted = resolve; });
  await page.route('**/web/images', async route => {
    const request = ++requests;
    if (request === 1) return route.fulfill({ status: 503 });
    if (request === 2) {
      markStarted();
      await pending;
      return route.fulfill({ status: 503 }).catch(() => {});
    }
    return route.continue();
  });
  await page.goto(new URL('/resources/images', baseURL).href);
  const body = page.locator('#images-body');
  const retry = page.getByRole('button', { name: 'Retry', exact: true });
  await expect(retry).toBeVisible();
  await body.evaluate(el => {
    el.addEventListener('htmx:beforeRequest', event => {
      event.detail.xhr.addEventListener('abort', () => { el.dataset.priorRequestAborted = 'true'; }, { once: true });
    }, { once: true });
    htmx.trigger(el, 'inventory-refresh');
  });
  await started;
  await retry.click();
  await expect(body).toHaveAttribute('data-prior-request-aborted', 'true');
  release();
  await expect(body).toContainText('grafana/grafana');
  await expect(body).not.toContainText('Images not readable');
  expect(requests).toBe(3);
});

test('engine inventory error offers retry', async ({ page }) => {
  let requests = 0;
  await page.route('**/web/images', route => {
    if (++requests === 1) return route.fulfill({ status: 200, contentType: 'text/html', body: '<tr><td colspan="5"><div role="alert">Images not readable</div><button hx-get="/web/images" hx-target="#images-body" hx-swap="innerHTML">Retry</button></td></tr>' });
    return route.continue();
  });
  await page.goto(new URL('/resources/images', baseURL).href);
  await expect(page.locator('#images-body').getByRole('alert')).toContainText('Images not readable');
  await page.locator('#images-body').getByRole('button', { name: 'Retry' }).click();
  await expect(page.locator('#images-body')).toContainText('grafana/grafana');
});
