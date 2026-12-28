const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

const base = process.env.BRINE_FIXTURE_BASE_URL;
const big = process.env.BRINE_BIG_FIXTURE_BASE_URL;
const down = process.env.BRINE_DOWN_FIXTURE_BASE_URL;

for (const theme of ['dark', 'light']) {
  test.describe(`stacks list (${theme})`, () => {
    test.beforeEach(async ({ page }) => {
      await page.addInitScript(value => localStorage.setItem('theme', value), theme);
    });

    test('chips filter by observed state and counts add up', async ({ page }) => {
      await page.goto(`${big}/stacks`);
      const table = page.getByRole('table', { name: 'Stacks' });
      await expect(table.locator('tbody tr.ui-row')).toHaveCount(5);
      const chip = name => page.getByRole('button', { name: new RegExp(`^${name}`) });
      await expect(chip('All')).toContainText('5');
      await chip('Needs you').click();
      await expect(table.locator('tbody tr.ui-row:visible')).toHaveCount(2);
      await expect(table.locator('tbody tr.ui-row:visible').first()).toContainText('ingest');
      await chip('Stopped').click();
      await expect(table.locator('tbody tr.ui-row:visible')).toHaveCount(1);
      await expect(table).toContainText('media');
      await chip('All').click();
      await page.getByRole('textbox', { name: 'Filter stacks' }).fill('obs');
      await expect(table.locator('tbody tr.ui-row:visible')).toHaveCount(1);
      await page.getByRole('textbox', { name: 'Filter stacks' }).fill('nothing-matches');
      await expect(page.getByText('No stacks match the filter.')).toBeVisible();
    });

    test('a big stack says what is wrong in its row, which leads to its containers', async ({ page }) => {
      await page.goto(`${big}/stacks`);
      const row = page.locator('#stack-row-ingest');
      await expect(row.locator('[data-stack-words]')).toHaveText('2 down');
      await expect(row.getByRole('img', { name: /46 containers/ })).toBeVisible();
      await row.getByRole('link', { name: 'ingest' }).click();
      await expect(page).toHaveURL(/\/stacks\/local\/ingest$/);
    });

    test('the view and the sort are chosen with the keyboard; the view is kept by the browser', async ({ page }) => {
      await page.goto(`${big}/stacks`);
      const names = () => page.locator('[data-stack]').evaluateAll(rows => rows.map(row => row.dataset.stack));
      const byName = page.getByRole('button', { name: 'Name', exact: true });
      await byName.focus();
      await page.keyboard.press('Enter');
      await expect(byName.locator('..')).toHaveAttribute('aria-sort', 'ascending');
      expect(await names()).toEqual([...await names()].sort());
      await page.keyboard.press('Enter');
      await expect(byName.locator('..')).toHaveAttribute('aria-sort', 'descending');
      expect(await names()).toEqual([...await names()].sort().reverse());
      await page.getByRole('button', { name: 'List', exact: true }).focus();
      await page.keyboard.press('Enter');
      await expect(page.locator('[data-stack-list][data-view="list"]')).toBeVisible();
      await page.reload();
      await expect(page.locator('[data-stack-list][data-view="list"]')).toBeVisible();
      await expect(page.getByRole('button', { name: 'List', exact: true })).toHaveAttribute('aria-pressed', 'true');
      await expect(page.getByRole('table')).toHaveCount(0);
      // The Dashboard keeps its own choice.
      await page.goto(`${big}/`);
      await expect(page.locator('[data-stack-list]')).toHaveAttribute('data-view', 'list');
      await page.getByRole('button', { name: 'Table', exact: true }).click();
      await expect(page.locator('[data-stack-list][data-view="table"]')).toBeVisible();
      await page.goto(`${big}/stacks`);
      await expect(page.locator('[data-stack-list]')).toHaveAttribute('data-view', 'list');
    });

    test('an unreadable inventory is unavailable, never zero or running', async ({ page }) => {
      await page.goto(`${down}/stacks`);
      const row = page.locator('#stack-row-homepage');
      await expect(row).toHaveAttribute('data-level', 'unknown');
      await expect(row.locator('.ui-mark')).toHaveClass(/ui-mark-unknown/);
      await expect(row.locator('[data-stack-words]')).toHaveText(/not (read|known)/);
      await expect(row.getByRole('img', { name: 'Running' })).toHaveCount(0);
    });

    test('rows open on Enter through the keyboard layer', async ({ page }) => {
      await page.goto(`${base}/stacks`);
      await page.locator('#stack-open-media').focus();
      await page.keyboard.press('Enter');
      await expect(page).toHaveURL(/\/stacks\/local\/media$/);
    });
  });

  test.describe(`stack detail (${theme})`, () => {
    test.beforeEach(async ({ page }) => {
      await page.addInitScript(value => localStorage.setItem('theme', value), theme);
    });

    test('action bar is visible, Overview is the default tab, disabled controls say why', async ({ page }) => {
      await page.goto(`${base}${stackPath('media')}`);
      const actions = page.getByRole('group', { name: 'Stack actions' });
      for (const name of ['Plan', 'Update', 'Start', 'Stop', 'Restart', 'Down', 'Teardown', 'Delete']) {
        await expect(actions.getByRole('button', { name: new RegExp(`^${name}( p)?$`) })).toBeVisible();
      }
      await expect(page.getByRole('tab', { name: 'Overview', exact: true })).toHaveAttribute('aria-selected', 'true');
      const disabled = actions.locator('button:disabled');
      for (const button of await disabled.all()) {
        expect((await button.getAttribute('data-tip')) || (await button.getAttribute('aria-describedby')) || '', 'disabled control explains itself').not.toBe('');
      }
    });

    test('a big stack is grouped by service on the Overview, problems first and shown', async ({ page }) => {
      await page.goto(`${big}${stackPath('ingest')}?tab=containers`);
      await expect(page.getByRole('tab', { name: 'Overview', exact: true })).toHaveAttribute('aria-selected', 'true');
      const inventory = page.locator('#stack-containers');
      const worker = inventory.locator('li[data-group="worker"]');
      const rows = worker.locator('li[data-row]:visible');
      await expect(inventory.locator('li[data-group]').first()).toHaveAttribute('data-group', 'worker');
      // Only the ones that need a look, until the service is opened.
      const wrong = await worker.locator('.stack-row-wrong').count();
      expect(wrong).toBeGreaterThan(0);
      await expect(rows).toHaveCount(wrong);
      await expect(rows.first().getByRole('img', { name: /crashed|wrong/i }).or(rows.first().locator('.ui-word-wrong')).first()).toBeVisible();
      await expect(inventory.locator('li[data-group="api"] li[data-row]:visible')).toHaveCount(0);
      const toggle = worker.getByRole('button', { name: /^worker ×/ });
      await toggle.focus();
      await page.keyboard.press('Enter');
      await expect(rows).toHaveCount(30);
      await expect(toggle).toHaveAttribute('aria-expanded', 'true');
      await expect(toggle).toBeFocused();
    });

    test('unavailable inventory is shown as unknown on the stack page', async ({ page }) => {
      await page.goto(`${down}${stackPath('homepage')}`);
      await expect(page.locator('#stack-state').getByRole('img')).toHaveAccessibleName(/unavailable.*unknown/i);
      await expect(page.locator('#stack-state [data-observed]')).not.toHaveAttribute('data-total');
      await expect(page.locator('#stack-containers').getByRole('alert')).toContainText('Containers not readable');
    });
  });
}

test('phone stack list shows two-line rows with the stack in reach', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 850 });
  await page.goto(`${big}/stacks`);
  const row = page.locator('#stack-row-ingest');
  await expect(row.getByRole('link', { name: 'ingest' })).toBeInViewport({ ratio: 1 });
  await expect(row.locator('[data-stack-words]')).toBeInViewport({ ratio: 1 });
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
});

test('phone stack detail keeps lifecycle actions visible without overflow', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 850 });
  await page.goto(`${base}${stackPath('media')}`);
  // Plan is on the bar; the others are one tap away, words and all.
  const actions = page.getByRole('group', { name: 'Stack actions' });
  await expect(actions.getByRole('button', { name: /^Plan( p)?$/ })).toBeInViewport();
  await actions.getByRole('button', { name: 'More' }).click();
  for (const id of ['#host-teardown-button', '#stack-delete-button']) {
    const control = page.locator(`#actions-sheet ${id}`);
    await control.scrollIntoViewIfNeeded();
    await expect(control).toBeInViewport();
  }
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
});

test('Plan keyboard shortcut and palette actions exist; the other actions have no single key', async ({ page }) => {
  await page.goto(`${base}${stackPath('media')}`);
  const plan = page.locator('#host-plan-button');
  await expect(plan).toHaveAttribute('data-key', 'p');
  await expect(plan).toHaveAttribute('aria-keyshortcuts', 'p');
  await expect(plan).toHaveAttribute('data-palette-action', 'Plan');
  // The visible key hint must not leak into the accessible name.
  await expect(page.getByRole('button', { name: 'Plan', exact: true })).toHaveAttribute('id', 'host-plan-button');
  // Teardown is never run from the palette.
  await expect(page.locator('#host-teardown-button')).not.toHaveAttribute('data-palette-action', /.+/);
  await expect(page.locator('#host-teardown-button')).not.toHaveAttribute('data-key', /.+/);
  for (const id of ['start', 'stop', 'restart', 'down']) {
    const button = page.locator(`#host-${id}-button`);
    await expect(button).not.toHaveAttribute('data-key', /.+/);
    await expect(button).toHaveAttribute('data-palette-action', id[0].toUpperCase() + id.slice(1));
  }
});
