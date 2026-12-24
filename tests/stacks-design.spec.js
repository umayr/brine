const { test, expect } = require('@playwright/test');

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
      await chip('Needs attention').click();
      await expect(table.locator('tbody tr.ui-row:visible')).toHaveCount(2);
      await expect(table.locator('tbody tr.ui-row:visible').first()).toContainText('ingest');
      await chip('Stopped').click();
      await expect(table.locator('tbody tr.ui-row:visible')).toHaveCount(1);
      await expect(table).toContainText('media');
      await chip('All').click();
      await page.getByPlaceholder('Filter stacks').fill('obs');
      await expect(table.locator('tbody tr.ui-row:visible')).toHaveCount(1);
      await page.getByPlaceholder('Filter stacks').fill('nothing-matches');
      await expect(page.getByText('No stacks match the filter.')).toBeVisible();
    });

    test('expanding a big stack shows summary, problems first and a link to all containers', async ({ page }) => {
      await page.goto(`${big}/stacks`);
      const row = page.locator('#stack-row-ingest');
      await row.getByRole('button', { name: /Show containers of ingest/ }).click();
      await expect(row).toHaveAttribute('aria-expanded', 'true');
      const expansion = page.locator('#stack-exp-ingest');
      await expect(expansion).toBeVisible();
      await expect(expansion).toContainText('exited (1)');
      await expect(expansion).toContainText('worker ×30');
      await expect(expansion.getByRole('link', { name: /Open all 46 containers/ })).toHaveAttribute('href', '/stacks/ingest?tab=containers');
      await row.getByRole('button', { name: /Show containers of ingest/ }).click();
      await expect(expansion).toBeHidden();
    });

    test('columns menu persists in the browser', async ({ page }) => {
      await page.goto(`${big}/stacks`);
      const table = page.getByRole('table', { name: 'Stacks' });
      await expect(table.getByRole('columnheader', { name: 'Engine' })).toBeHidden();
      await page.locator('[data-stack-columns] summary').click();
      await page.getByLabel('Engine').check();
      await expect(table.getByRole('columnheader', { name: 'Engine' })).toBeVisible();
      await page.reload();
      await expect(table.getByRole('columnheader', { name: 'Engine' })).toBeVisible();
    });

    test('an unreadable inventory is unavailable, never zero or running', async ({ page }) => {
      await page.goto(`${down}/stacks`);
      const row = page.locator('#stack-row-homepage');
      await expect(row).toContainText('Unavailable');
      await expect(row.locator('td[data-col="services"]')).toContainText('?');
      await expect(row.locator('td[data-col="services"]')).not.toContainText('0');
      await expect(row.getByText('Running', { exact: true })).toHaveCount(0);
    });

    test('rows open on Enter through the keyboard layer', async ({ page }) => {
      await page.goto(`${base}/stacks`);
      await page.locator('#stack-row-media .ui-cell-name a').focus();
      await page.keyboard.press('Enter');
      await expect(page).toHaveURL(/\/stacks\/media$/);
    });
  });

  test.describe(`stack detail (${theme})`, () => {
    test.beforeEach(async ({ page }) => {
      await page.addInitScript(value => localStorage.setItem('theme', value), theme);
    });

    test('action bar is visible, Overview is the default tab, disabled controls say why', async ({ page }) => {
      await page.goto(`${base}/stacks/media`);
      const actions = page.getByRole('group', { name: 'Stack actions' });
      for (const name of ['Plan', 'Update', 'Start', 'Stop', 'Restart', 'Down', 'Restore', 'Teardown', 'Delete']) {
        await expect(actions.getByRole('button', { name: new RegExp(`^${name}( p)?$`) })).toBeVisible();
      }
      await expect(page.getByRole('tab', { name: 'Overview', exact: true })).toHaveAttribute('aria-selected', 'true');
      await expect(actions.getByRole('button', { name: 'Restore' })).not.toContainText('…');
      const disabled = actions.locator('button:disabled');
      for (const button of await disabled.all()) {
        expect((await button.getAttribute('data-tip')) || (await button.getAttribute('aria-describedby')) || '', 'disabled control explains itself').not.toBe('');
      }
    });

    test('a big stack is grouped by service on the Overview, problems first and open', async ({ page }) => {
      await page.goto(`${big}/stacks/ingest?tab=containers`);
      await expect(page.getByRole('tab', { name: 'Overview', exact: true })).toHaveAttribute('aria-selected', 'true');
      const inventory = page.locator('#stack-containers');
      const worker = inventory.locator('tr[data-group="worker"]');
      await expect(inventory.locator('tr[data-group]').first()).toHaveAttribute('data-group', 'worker');
      await expect(worker).toHaveAttribute('aria-expanded', 'true');
      await expect(inventory.locator('tr[data-member-of="worker"]:visible')).toHaveCount(30);
      await expect(inventory.locator('tr[data-member-of="worker"]').first()).toContainText('exited (1)', { ignoreCase: true });
      await expect(inventory.locator('tr[data-member-of="api"]:visible')).toHaveCount(0);
      const toggle = worker.getByRole('button', { name: /^worker/ });
      await toggle.focus();
      await page.keyboard.press('Enter');
      await expect(inventory.locator('tr[data-member-of="worker"]:visible')).toHaveCount(0);
      await expect(toggle).toHaveAttribute('aria-expanded', 'false');
      await expect(toggle).toBeFocused();
    });

    test('unavailable inventory is shown as unknown on the stack page', async ({ page }) => {
      await page.goto(`${down}/stacks/homepage`);
      await expect(page.locator('#stack-state').getByRole('img')).toHaveAccessibleName(/unavailable.*unknown/i);
      await expect(page.locator('#stack-state [data-observed]')).not.toHaveAttribute('data-total');
      await expect(page.locator('#stack-containers').getByRole('alert')).toContainText('inventory is unavailable');
    });
  });
}

test('phone stack list shows two-line cards with actions in reach', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 850 });
  await page.goto(`${big}/stacks`);
  const row = page.locator('#stack-row-ingest');
  await expect(row.getByRole('link', { name: 'Review' })).toBeInViewport();
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
});

test('phone stack detail keeps lifecycle actions visible without overflow', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 850 });
  await page.goto(`${base}/stacks/media`);
  // Plan is on the bar; the others are one tap away, words and all.
  const actions = page.getByRole('group', { name: 'Stack actions' });
  await expect(actions.getByRole('button', { name: /^Plan( p)?$/ })).toBeInViewport();
  await actions.getByRole('button', { name: 'More' }).click();
  for (const id of ['button[data-open-history]', '#host-teardown-button', '#stack-delete-button']) {
    const control = page.locator(`#actions-sheet ${id}`);
    await control.scrollIntoViewIfNeeded();
    await expect(control).toBeInViewport();
  }
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
});

test('Plan keyboard shortcut and palette actions exist; the other actions have no single key', async ({ page }) => {
  await page.goto(`${base}/stacks/media`);
  const plan = page.locator('#host-plan-button');
  await expect(plan).toHaveAttribute('data-key', 'p');
  await expect(plan).toHaveAttribute('aria-keyshortcuts', 'p');
  await expect(plan).toHaveAttribute('data-palette-action', 'Plan');
  // The visible key hint must not leak into the accessible name.
  await expect(page.getByRole('button', { name: 'Plan', exact: true })).toHaveAttribute('id', 'host-plan-button');
  for (const id of ['start', 'stop', 'restart', 'down', 'teardown']) {
    const button = page.locator(`#host-${id}-button`);
    await expect(button).not.toHaveAttribute('data-key', /.+/);
    await expect(button).toHaveAttribute('data-palette-action', id[0].toUpperCase() + id.slice(1));
  }
});
