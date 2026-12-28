const { test, expect } = require('@playwright/test');
const { startScenarios } = require('./helpers/scenario-fixture.cjs');
const { testPort } = require('./helpers/ports.cjs');
const { stackPath } = require('./helpers/stack.cjs');

// A stack without an address and with one published port: a link where the
// browser reached Brine directly, and text through a proxy.
let fixtures;
test.describe.configure({ mode: 'serial' });
test.beforeAll(async () => { fixtures = await startScenarios({ ports: testPort(126) }); });
test.afterAll(() => fixtures?.stop());

const head = page => page.locator('.stack-head');
const fits = async (page, width) => expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);

for (const width of [1280, 390]) {
  test(`the stack's page links the port at ${width} px, and o opens it`, async ({ page }) => {
    await page.setViewportSize({ width, height: 844 });
    await page.goto(fixtures.urls.ports + stackPath('homepage'));
    const link = head(page).locator('a.stack-address');
    await expect(link).toHaveText(':8201');
    await expect(link).toHaveAttribute('href', 'http://127.0.0.1:8201');
    await expect(link).toHaveAttribute('target', '_blank');
    await expect(link).toHaveAttribute('rel', 'noopener noreferrer');
    await fits(page, width);
    await page.context().route('http://127.0.0.1:8201/**', route => route.fulfill({ body: 'the app' }));
    const popup = page.waitForEvent('popup');
    await page.keyboard.press('o');
    await expect(await popup).toHaveURL('http://127.0.0.1:8201/');
  });

  test(`through a proxy the stack's page has the port as text at ${width} px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 844 });
    await page.setExtraHTTPHeaders({ 'X-Forwarded-Proto': 'https' });
    for (const [name, text] of [['homepage', ':8201'], ['observability', ':29710, only on this machine']]) {
      await page.goto(fixtures.urls.ports + stackPath(name));
      await expect(head(page).locator('[data-stack-port]')).toHaveText(text);
      await expect(head(page).locator('a.stack-address')).toHaveCount(0);
      await fits(page, width);
    }
  });
}

test('the table says the same, and the search finds a stack by its port', async ({ page }) => {
  await page.goto(fixtures.urls.ports + '/stacks');
  const row = name => page.locator(`tr[data-stack="${name}"]`);
  await expect(row('homepage').locator('[data-stack-address]')).toHaveAttribute('href', 'http://127.0.0.1:8201');
  await expect(row('observability').locator('[data-stack-address]')).toHaveAttribute('href', 'http://127.0.0.1:29710');
  await page.keyboard.press('ControlOrMeta+k');
  await page.getByRole('combobox').fill('29710');
  await expect(page.getByRole('option', { name: /^observability/ })).toBeVisible();

  await page.setExtraHTTPHeaders({ 'X-Forwarded-Proto': 'https' });
  await page.goto(fixtures.urls.ports + '/stacks');
  await expect(row('homepage').locator('.ui-tv-address')).toHaveText(':8201');
  await expect(row('observability').locator('.ui-tv-address')).toHaveText(':29710, only on this machine');
  await expect(page.locator('[data-stack-address]')).toHaveCount(0);
  await page.locator('input[data-filter]').fill('8201');
  await expect(page.locator('[data-stack]:visible')).toHaveAttribute('data-stack', 'homepage');
});
