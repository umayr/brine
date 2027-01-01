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
  test(`outgoing endpoints list persisted data at ${width}px`, async ({ browser }) => {
    const { context, page } = await open(browser, width, inventory => ({
      ...inventory, can_manage: true, deliveries: [],
      endpoints: [endpoint('alpha', 'Alpha receiver', true), endpoint('beta', 'Beta receiver', false)],
    }));
    const alpha = page.getByRole('article', { name: 'Alpha receiver' });
    await expect(alpha).toContainText('https://alpha.example.test/hook');
    await expect(alpha).toContainText('2 events');
    // Being on is not said, and no delivery is invented where none is recorded.
    await expect(alpha.locator('.ui-state')).toHaveCount(0);
    await expect(page.getByRole('article', { name: 'Beta receiver' }).locator('.ui-state')).toHaveText('paused');
    await expect(alpha.getByRole('button', { name: 'Rotate secret of Alpha receiver' })).toBeVisible();
    await alpha.getByRole('button', { name: '2 events' }).press('Enter');
    await expect(alpha).toContainText('An operation ended');
    await page.getByRole('link', { name: 'Deliveries', exact: true }).click();
    await expect(page.getByRole('heading', { name: 'No deliveries' })).toBeVisible();
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
    await context.close();
  });
}

test('a read-only operator sees the list without management actions', async ({ browser }) => {
  const { context, page } = await open(browser, 1440, inventory => ({ ...inventory, can_manage: false, deliveries: [], endpoints: [endpoint('alpha', 'Alpha receiver', true)] }));
  await expect(page.getByRole('article', { name: 'Alpha receiver' })).toBeVisible();
  await expect(page.getByRole('button', { name: /^Rotate secret/ })).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Add endpoint' })).toHaveCount(0);
  await context.close();
});

test('a request that a hold refused says why, not its code', async ({ browser }) => {
  const { context, page } = await open(browser, 1440, inventory => ({
    ...inventory, damaged_requests: 0,
    requests: [{ id: 'held', idempotency_key: 'held-1', trigger_id: 'none', status: 'rejected', reason: 'source_proposed', binding: { action: 'deploy' }, updated_at: '2026-01-01T00:00:00Z' }],
  }));
  await page.getByRole('link', { name: 'Incoming', exact: true }).click();
  const requests = page.getByRole('table', { name: 'Incoming requests' });
  await expect(requests).toContainText('Refused, because a proposed change to the stack\'s files was accepted and no person has deployed it since.');
  await expect(requests).not.toContainText('source_proposed');
  await context.close();
});
