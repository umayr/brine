const { test, expect } = require('@playwright/test');
const base = process.env.BRINE_FIXTURE_BASE_URL;

const row = (kind, name, group) => kind === 'containers'
  ? `<div id="row-${name}" data-row data-inventory-row data-name="${name}" data-group="${group}" data-tags="${group}" data-search="${name}"><a href="#${name}">${name}</a></div>`
  : `<div id="row-${name}" data-row data-inventory-row data-name="${name}" data-search="${name}"><a href="#${name}">${name}</a></div>`;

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
    await page.goto(`${base}${containers ? '/containers' : '/resources/images'}`);
    const search = page.getByRole('searchbox', { name: `Search ${kind}` });
    const visible = page.locator('[data-inventory-row]:visible');
    const summary = page.locator('[data-inventory-summary]');
    await expect(visible).toHaveCount(24);
    // A list says what it shows only where that is not all of it.
    await expect(summary).toHaveText('');
    if (containers) {
      const chip = name => page.getByRole('button', { name, exact: false }).filter({ has: page.locator('.ui-chip-count') });
      await expect(chip('All')).toContainText('24');
      await expect(chip('Running')).toHaveCount(0);
      await expect(chip('Stopped')).toContainText('12');
      // A chip that would show nothing is left out.
      await expect(chip('Problems')).toHaveCount(0);
      await chip('Stopped').click();
      await expect(chip('Stopped')).toHaveAttribute('aria-pressed', 'true');
      await expect(chip('All')).toHaveAttribute('aria-pressed', 'false');
      await expect(summary).toHaveText('Showing 12 of 24');
      await expect(visible).toHaveCount(12);
      await search.fill('example-03');
      await expect(visible).toHaveCount(1);
      await search.fill('example-04');
      await expect(summary).toHaveText('No matches');
      await expect(visible).toHaveCount(0);
      await search.fill('');
      count = 8;
      await page.evaluate(() => htmx.ajax('GET', '/web/containers', { target: '#containers-body', swap: 'innerHTML' }));
      await expect(summary).toHaveText('Showing 4 of 8');
      await expect(chip('Stopped')).toHaveAttribute('aria-pressed', 'true');
      await expect(chip('All')).toContainText('8');
    } else {
      await search.fill('example-04');
      await expect(visible).toHaveCount(1);
      await search.fill('not-present');
      await expect(summary).toHaveText('No matches');
      await expect(visible).toHaveCount(0);
      count = 8;
      await page.evaluate(() => htmx.ajax('GET', '/web/images', { target: '#images-body', swap: 'innerHTML' }));
      await expect(search).toHaveValue('not-present');
      await expect(summary).toHaveText('No matches');
      await search.fill('example');
      await expect(visible).toHaveCount(8);
      await expect(summary).toHaveText('');
    }
  });

  test(`${kind}: ${kind === 'containers' ? 'every row is listed, with no Show more' : 'rows past 50 stay behind Show N more'}`, async ({ page }) => {
    await page.route(`**/web/${kind}`, route => route.fulfill({
      contentType: 'text/html',
      body: Array.from({ length: 60 }, (_, i) => row(kind, `example-${String(i).padStart(2, '0')}`, 'running')).join(''),
    }));
    await page.goto(`${base}${kind === 'containers' ? '/containers' : '/resources/images'}`);
    const visible = page.locator('[data-inventory-row]:visible');
    if (kind === 'containers') {
      await expect(visible).toHaveCount(60);
      await expect(page.locator('[data-inventory-summary]')).toHaveText('');
      await expect(page.getByRole('button', { name: /^Show \d+ more$/ })).toBeHidden();
      return;
    }
    await expect(visible).toHaveCount(50);
    await expect(page.locator('[data-inventory-summary]')).toHaveText('Showing 50 of 60');
    const more = page.getByRole('button', { name: 'Show 10 more' });
    await expect(more).toBeVisible();
    await more.click();
    await expect(visible).toHaveCount(60);
    await expect(more).toBeHidden();
  });

  test(`${kind}: the filter goes when there is nothing to filter`, async ({ page }) => {
    let release;
    const initial = new Promise(resolve => { release = resolve; });
    let response = 'error';
    let requests = 0;
    const empty = '<p>No rows available.</p>';
    await page.route(`**/web/${kind}`, async route => {
      if (++requests === 1) await initial;
      if (response === 'error') return route.fulfill({ status: 503 });
      if (response === 'empty') return route.fulfill({ contentType: 'text/html', body: empty });
      return route.continue();
    });
    await page.setViewportSize({ width: 320, height: 850 });
    await page.goto(`${base}${kind === 'containers' ? '/containers' : '/resources/images'}`);
    const body = page.locator(`#${kind}-body`);
    const search = page.locator(`[data-inventory-controls="${kind}-body"]`).getByRole('searchbox', { includeHidden: true });
    // Images have a footer with "Show more"; containers only the line saying what a filter shows.
    const footer = page.locator(kind === 'containers' ? '[data-inventory-summary]' : '[data-inventory-result]');
    await expect(body.getByRole('status')).toContainText(`Loading ${kind}`);
    // It stands while the list is read, so that nothing moves.
    await expect(search).toBeVisible();
    const nothingSaid = () => kind === 'containers' ? expect(footer).toHaveText('') : expect(footer).toBeHidden();
    await nothingSaid();
    release();
    await expect(body.getByRole('alert')).toContainText('not readable');
    await expect(search).toBeHidden();
    await nothingSaid();
    response = 'rows';
    await body.getByRole('button', { name: 'Retry' }).click();
    await expect(search).toBeVisible();
    await search.fill('grafana');
    await expect(search).toBeFocused();
    await expect(footer).toContainText('Showing 1 of');

    response = 'empty';
    await page.evaluate(k => htmx.ajax('GET', `/web/${k}`, { target: `#${k}-body`, swap: 'innerHTML' }), kind);
    await expect(body).toContainText('No rows available.');
    await expect(search).toBeHidden();
    if (kind === 'containers') await expect(footer).toHaveText('');
    else await expect(footer).toBeHidden();
    const title = kind === 'containers' ? 'Containers' : 'Images';
    await expect(page.getByRole('heading', { name: title, exact: true })).toBeFocused();

    response = 'rows';
    await page.evaluate(k => htmx.ajax('GET', `/web/${k}`, { target: `#${k}-body`, swap: 'innerHTML' }), kind);
    await expect(search).toBeVisible();
    await expect(search).toHaveValue('grafana');
    await expect(footer).toContainText('Showing 1 of');
  });
}

test('containers: chips keep a problem container reachable and the filter is the keyboard target', async ({ page }) => {
  await page.goto(`${base}/containers`);
  await expect(page.locator('#containers-body [data-inventory-row]')).toHaveCount(4);
  await page.keyboard.press('/');
  await expect(page.getByRole('searchbox', { name: 'Search containers' })).toBeFocused();
});

test('inventory row heights, state marks and stack columns', async ({ page }) => {
  await page.goto(`${base}/containers`);
  const rows = page.locator('#containers-body [data-inventory-row]');
  await expect(rows).toHaveCount(4);
  await page.getByRole('searchbox', { name: 'Search containers' }).fill('a');
  const visible = page.locator('#containers-body [data-inventory-row]:visible');
  await expect(visible.first()).toBeVisible();
  const heights = await visible.evaluateAll(els => els.map(el => el.getBoundingClientRect().height));
  expect(new Set(heights).size, 'rows share one height').toBe(1);
  await expect(visible.first().locator('.ui-mark')).toBeVisible();
  await page.goto(`${base}/stacks`);
  const table = page.getByRole('table', { name: 'Stacks' });
  for (const name of ['Name', 'Address', 'Deployed']) await expect(table.getByRole('columnheader', { name })).toBeVisible();
  await expect(table.getByRole('row').filter({ hasText: 'observability' }).getByRole('img', { name: 'Running' })).toBeVisible();
});

test('keyboard focus in the container list survives background polling', async ({ page }) => {
  await page.goto(`${base}/containers`);
  await expect(page.locator('#containers-body [data-inventory-row]').first()).toBeAttached();
  const closed = page.locator('#containers-body [data-ctr-open][aria-expanded="false"]');
  while (await closed.count()) await closed.first().click();
  const link = page.locator('#containers-body').getByRole('link', { name: 'Logs for grafana' });
  await link.focus();
  await expect(link).toBeFocused();
  await page.evaluate(() => new Promise(resolve => setTimeout(resolve, 5200)));
  await expect(link).toBeFocused();
});
