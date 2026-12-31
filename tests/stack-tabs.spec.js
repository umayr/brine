const { test, expect } = require('@playwright/test');
const { stackPath, webStackPath } = require('./helpers/stack.cjs');

// History and Variables are read when their tab is opened. The rollback
// fixture's "library" has history and saved data.
const base = process.env.BRINE_ROLLBACK_BASE_URL;
const parts = ['/host/history', '/host/snapshots', '/variables'].map(part => webStackPath('library') + part);

// One sign-in for the file: the fixture limits them.
let cookies;
async function open(page, query = '') {
  const path = stackPath('library') + query;
  if (cookies) {
    await page.context().addCookies(cookies);
    await page.goto(base + path);
    return;
  }
  await page.goto(`${base}/login?next=${encodeURIComponent(path)}`);
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL(`**${path}`);
  cookies = await page.context().cookies();
}

function reads(page) {
  const seen = [];
  page.on('request', request => {
    const { pathname } = new URL(request.url());
    if (parts.includes(pathname)) seen.push(pathname.split('/').pop());
  });
  return seen;
}

const history = page => page.locator('#stack-host-history');
const snapshots = page => page.locator('#stack-snapshots');
const variables = page => page.locator('#stack-variables-content');
const loaded = async page => {
  await expect(history(page).locator('[data-host-record], [data-version]').first()).toBeVisible();
  await expect(snapshots(page).locator('[data-snapshot-list]')).toBeVisible();
};

test('a tab is read when it is opened, by keyboard too', async ({ page }) => {
  const seen = reads(page);
  await open(page);
  await expect(page.locator('#stack-containers [data-usage-service]').first()).toBeVisible();
  await page.waitForLoadState('networkidle');
  expect(seen).toEqual([]);

  await page.getByRole('tab', { name: 'Overview', exact: true }).focus();
  await page.keyboard.press('End');
  await page.keyboard.press('ArrowLeft');
  await expect(page.getByRole('tab', { name: 'History', exact: true })).toHaveAttribute('aria-selected', 'true');
  await loaded(page);
  expect(seen).not.toContain('variables');

  await page.getByRole('tab', { name: 'Variables', exact: true }).click();
  await expect(variables(page).getByRole('button', { name: 'Add variable' })).toBeVisible();
  expect(seen.filter(part => part === 'variables')).toHaveLength(1);
});

test('an address that opens a tab reads it', async ({ page }) => {
  await open(page, '?tab=history');
  await loaded(page);
  await open(page, '?tab=variables');
  await expect(variables(page).getByRole('button', { name: 'Add variable' })).toBeVisible();
  await page.goto(`${base}${stackPath('library')}#history`);
  await loaded(page);
});

test('a read that failed says so and can be tried again', async ({ page }) => {
  let fail = true;
  await page.route(url => parts.includes(url.pathname), route => fail ? route.fulfill({ status: 500, contentType: 'text/plain', body: 'no' }) : route.continue());
  await open(page, '?tab=history');
  await expect(history(page)).toContainText('History not readable');
  await expect(snapshots(page)).toContainText('Saved data not readable');
  fail = false;
  await history(page).getByRole('button', { name: 'Retry' }).press('Enter');
  await snapshots(page).getByRole('button', { name: 'Retry' }).press('Enter');
  await loaded(page);

  // Once read, a later read that fails keeps what is there.
  fail = true;
  await page.getByRole('tab', { name: 'Overview', exact: true }).click();
  const answered = page.waitForResponse(response => new URL(response.url()).pathname === parts[0]);
  await page.getByRole('tab', { name: 'History', exact: true }).click();
  await answered;
  await expect(page.getByText('Not refreshed').first()).toBeVisible();
  await loaded(page);
  await expect(history(page)).not.toContainText('History not readable');

  await page.getByRole('tab', { name: 'Variables', exact: true }).click();
  await expect(variables(page)).toContainText('Variables not readable');
  fail = false;
  await variables(page).getByRole('button', { name: 'Retry' }).click();
  await expect(variables(page).getByRole('button', { name: 'Add variable' })).toBeVisible();
});

test('a read that gets no answer in time says so', async ({ page }) => {
  await page.route(url => url.pathname === parts[2], () => {});
  await open(page);
  await variables(page).evaluate(part => part.setAttribute('hx-request', '{"timeout":300}'));
  await page.getByRole('tab', { name: 'Variables', exact: true }).click();
  await expect(variables(page)).toContainText('Variables not readable');
});
