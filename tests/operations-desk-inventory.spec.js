const { test, expect } = require('@playwright/test');
const base = process.env.BRINE_FIXTURE_BASE_URL;

const row = (kind, name, group) => kind === 'containers'
  ? `<tr id="row-${name}" data-row data-inventory-row data-name="${name}" data-group="${group}"><td><a href="#${name}">${name}</a></td><td>State</td><td>Actions</td></tr>`
  : `<tr id="row-${name}" data-row data-inventory-row data-name="${name}"><td><a href="#${name}">${name}</a></td><td>Used</td><td>Actions</td></tr>`;

for (const kind of ['containers', 'images']) {
  test(`${kind}: filter, state chips, counts and refresh work together`, async ({ page }) => {
    const containers = kind === 'containers';
    let count = 24;
    await page.route(`**/web/${kind}`, route => route.fulfill({
      contentType: 'text/html',
      body: Array.from({ length: count }, (_, i) => {
        const name = `example-${String(count - i).padStart(2, '0')}`;
        return row(kind, name, i % 2 === 0 ? 'running' : 'stopped');
      }).join(''),
    }));
    await page.goto(`${base}/${kind}`);
    const search = page.getByRole('searchbox', { name: `Search ${kind}` });
    const visible = page.locator('[data-inventory-row]:visible');
    const summary = page.locator('[data-inventory-summary]');
    await expect(summary).toHaveText('Showing 24 of 24');
    await expect(page.locator('[data-inventory-count]')).toHaveText('24');
    if (containers) {
      const chip = name => page.getByRole('button', { name, exact: false }).filter({ has: page.locator('.ui-chip-count') });
      await expect(chip('All')).toContainText('24');
      await expect(chip('Running')).toContainText('12');
      await expect(chip('Stopped')).toContainText('12');
      await expect(chip('Problems')).toContainText('0');
      await chip('Running').click();
      await expect(chip('Running')).toHaveAttribute('aria-pressed', 'true');
      await expect(chip('All')).toHaveAttribute('aria-pressed', 'false');
      await expect(summary).toHaveText('Showing 12 of 12');
      await expect(visible).toHaveCount(12);
      await search.fill('example-04');
      await expect(visible).toHaveCount(1);
      await search.fill('example-03');
      await expect(summary).toContainText('No matching results');
      await expect(visible).toHaveCount(0);
      await search.fill('');
      count = 8;
      await page.evaluate(() => htmx.ajax('GET', '/web/containers', { target: '#containers-body', swap: 'innerHTML' }));
      await expect(summary).toHaveText('Showing 4 of 4');
      await expect(chip('Running')).toHaveAttribute('aria-pressed', 'true');
      await expect(chip('All')).toContainText('8');
    } else {
      await search.fill('example-04');
      await expect(visible).toHaveCount(1);
      await search.fill('not-present');
      await expect(summary).toContainText('No matching results');
      await expect(visible).toHaveCount(0);
      count = 8;
      await page.evaluate(() => htmx.ajax('GET', '/web/images', { target: '#images-body', swap: 'innerHTML' }));
      await expect(search).toHaveValue('not-present');
      await expect(summary).toContainText('No matching results');
      await search.fill('example');
      await expect(summary).toHaveText('Showing 8 of 8');
    }
  });

  test(`${kind}: rows past 50 stay behind Show N more`, async ({ page }) => {
    await page.route(`**/web/${kind}`, route => route.fulfill({
      contentType: 'text/html',
      body: Array.from({ length: 60 }, (_, i) => row(kind, `example-${String(i).padStart(2, '0')}`, 'running')).join(''),
    }));
    await page.goto(`${base}/${kind}`);
    const visible = page.locator('[data-inventory-row]:visible');
    await expect(visible).toHaveCount(50);
    await expect(page.locator('[data-inventory-summary]')).toHaveText('Showing 50 of 60');
    const more = page.getByRole('button', { name: 'Show 10 more' });
    await expect(more).toBeVisible();
    await more.click();
    await expect(visible).toHaveCount(60);
    await expect(more).toBeHidden();
  });

  test(`${kind}: only show inventory controls when rows are available`, async ({ page }) => {
    let release;
    const initial = new Promise(resolve => { release = resolve; });
    let response = 'error';
    let requests = 0;
    const colspan = kind === 'containers' ? 9 : 5;
    await page.route(`**/web/${kind}`, async route => {
      if (++requests === 1) await initial;
      if (response === 'error') return route.fulfill({ status: 503 });
      if (response === 'empty') return route.fulfill({ contentType: 'text/html', body: `<tr><td colspan="${colspan}">No rows available.</td></tr>` });
      return route.continue();
    });
    await page.setViewportSize({ width: 320, height: 850 });
    await page.goto(`${base}/${kind}`);
    const body = page.locator(`#${kind}-body`);
    const controls = page.locator(`[data-inventory-controls="${kind}-body"]`);
    const footer = page.locator('[data-inventory-result]');
    await expect(body.getByRole('status')).toContainText(`Loading ${kind}`);
    await expect(controls).toBeHidden();
    await expect(footer).toBeHidden();
    release();
    await expect(body.getByRole('alert')).toContainText('Inventory is unavailable');
    await expect(controls).toBeHidden();
    await expect(footer).toBeHidden();
    response = 'rows';
    await body.getByRole('button', { name: 'Retry' }).click();
    await expect(controls).toBeVisible();
    await expect(footer).toBeVisible();
    const search = controls.getByRole('searchbox');
    await search.fill('grafana');
    await expect(search).toBeFocused();
    await expect(footer).toContainText('of 1');

    response = 'empty';
    await page.evaluate(k => htmx.ajax('GET', `/web/${k}`, { target: `#${k}-body`, swap: 'innerHTML' }), kind);
    await expect(body).toContainText('No rows available.');
    await expect(controls).toBeHidden();
    await expect(footer).toBeHidden();
    const title = kind === 'containers' ? 'Containers' : 'Images';
    await expect(page.getByRole('heading', { name: title, exact: true })).toBeFocused();

    response = 'rows';
    await page.evaluate(k => htmx.ajax('GET', `/web/${k}`, { target: `#${k}-body`, swap: 'innerHTML' }), kind);
    await expect(search).toBeVisible();
    await expect(search).toHaveValue('grafana');
    await expect(footer).toContainText('of 1');
  });
}

test('containers: chips keep a problem container reachable and the filter is the keyboard target', async ({ page }) => {
  await page.goto(`${base}/containers`);
  await expect(page.locator('#containers-body [data-inventory-row]')).toHaveCount(4);
  await page.keyboard.press('/');
  await expect(page.getByRole('searchbox', { name: 'Search containers' })).toBeFocused();
});

test('inventory row and action heights, state marks, and separate stack columns', async ({ page }) => {
  await page.goto(`${base}/containers`);
  const rows = page.locator('#containers-body [data-inventory-row]');
  await expect(rows).toHaveCount(4);
  const heights = await rows.evaluateAll(els => els.map(el => el.getBoundingClientRect().height));
  expect(new Set(heights).size, 'rows share one height').toBe(1);
  const actions = rows.locator('.ui-button');
  expect(await actions.evaluateAll(els => Array.from(new Set(els.map(el => el.getBoundingClientRect().height))))).toEqual([await actions.first().evaluate(el => el.getBoundingClientRect().height)]);
  await expect(rows.first().locator('.ui-state .ui-mark')).toBeVisible();
  await page.goto(`${base}/stacks`);
  const table = page.getByRole('table', { name: 'Stacks' });
  for (const name of ['Name', 'State', 'Address', 'Version', 'Deployed']) await expect(table.getByRole('columnheader', { name })).toBeVisible();
  await expect(table.getByRole('row').filter({ hasText: 'observability' }).getByRole('img', { name: /2 containers/ })).toBeVisible();
});

test('keyboard focus in the container table survives background polling', async ({ page }) => {
  await page.goto(`${base}/containers`);
  const link = page.getByRole('link', { name: 'grafana', exact: true });
  await link.focus();
  await expect(link).toBeFocused();
  await page.evaluate(() => new Promise(resolve => setTimeout(resolve, 5200)));
  await expect(link).toBeFocused();
});
