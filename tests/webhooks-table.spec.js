const { test, expect } = require('@playwright/test');
const root = process.env.BRINE_WEBHOOK_FIXTURE_BASE_URL;
test.skip(!root, 'Requires the disposable authenticated webhook fixture');

// The inventory read is replaced in the browser so this spec never changes fixture state.
async function open(browser, width, route) {
  const context = await browser.newContext({ viewport: { width, height: 900 } });
  const page = await context.newPage();
  await page.goto(root + '/login?next=%2Fsettings%2Fwebhooks');
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL('**/settings/webhooks');
  const inventory = await (await context.request.get(root + '/api/webhooks/')).json();
  await page.route('**/api/webhooks/', r => r.fulfill({ json: route(inventory) }));
  await page.getByRole('button', { name: 'Refresh', exact: true }).click();
  return { context, page };
}
const endpoint = (id, name, enabled) => ({ id, name, url: `https://${id}.example.test/hook`, events: ['operation.completed', 'operation.failed'], stacks: [], enabled, version: 1 });

for (const width of [1440, 390]) {
  test(`outgoing endpoints are a table of persisted data at ${width}px`, async ({ browser }) => {
    const { context, page } = await open(browser, width, inventory => ({
      ...inventory, can_manage: true, deliveries: [],
      endpoints: [endpoint('alpha', 'Alpha receiver', true), endpoint('beta', 'Beta receiver', false)],
    }));
    await expect(page.getByRole('region', { name: 'Outgoing webhook endpoints' })).toBeVisible();
    const alpha = page.getByRole('row', { name: /^Alpha receiver/ });
    await expect(alpha).toContainText('https://alpha.example.test/hook');
    await expect(alpha).toContainText('2 events');
    await expect(alpha).toContainText('Never delivered');
    await expect(alpha.locator('.ui-state')).toHaveText('enabled');
    await expect(page.getByRole('row', { name: /^Beta receiver/ }).locator('.ui-state')).toHaveText('paused');
    // No delivery is invented: with none recorded the table says so and the recent list is empty.
    await expect(page.getByRole('heading', { name: 'No deliveries yet' })).toBeVisible();
    await expect(alpha.getByRole('button', { name: 'Rotate secret' })).toBeVisible();
    if (width === 1440) {
      await expect(page.getByRole('columnheader')).toHaveText(['Name', 'Events', 'Last delivery', 'State', 'Actions']);
    }
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
    await context.close();
  });
}

test('a read-only operator sees the table without management actions', async ({ browser }) => {
  const { context, page } = await open(browser, 1440, inventory => ({ ...inventory, can_manage: false, deliveries: [], endpoints: [endpoint('alpha', 'Alpha receiver', true)] }));
  await expect(page.getByRole('row', { name: /^Alpha receiver/ })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Rotate secret' })).toHaveCount(0);
  await expect(page.getByRole('button', { name: '+ Add endpoint' })).toHaveCount(0);
  await context.close();
});
