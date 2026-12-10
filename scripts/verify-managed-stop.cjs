// Synthetic loopback fixture only. No engine, agent binary or external credentials.
const assert = require('node:assert/strict');
const { chromium } = require(process.env.BRINE_MANUAL_STOP_BROWSER_MODULE);
const base = process.argv[2];
assert.equal(new URL(base).hostname, '127.0.0.1');
(async () => {
  const browser = await chromium.launch();
  try {
    const page = await browser.newPage({ viewport: { width: 390, height: 844 }, colorScheme: 'light' });
    await page.goto(`${base}/login`);
    await page.locator('#user').fill('admin');
    await page.locator('#password').fill('synthetic-password');
    await page.locator('form[action="/login"] button').click();
    await page.goto(`${base}/remote/deployment?host=demo`);
    assert.equal(await page.getByLabel('Managed stack name').count(), 1, 'new Stop label made the existing removal control ambiguous');
    const preview = page.locator('form[action="/remote/deployment/stop-preview"]');
    await preview.getByRole('textbox').fill('synthetic');
    await preview.getByRole('button', { name: 'Preview Stop', exact: true }).click();
    await page.getByRole('heading', { name: 'Deployment preview for synthetic', exact: true }).waitFor();
    const statusURL = new URL(await page.getByRole('link', { name: 'Open status link' }).getAttribute('href'), base);
    const id = statusURL.searchParams.get('id');
    assert.match(id, /^[a-f0-9]{32}$/);
    const form = page.locator('form[action="/remote/deployment/create"]');
    assert.equal(await form.locator('input[name=id]').inputValue(), id);
    const button = form.getByRole('button', { name: 'Stop stack', exact: true });
    for (const [colorScheme, viewport] of [
      ['light', { width: 390, height: 844 }],
      ['dark', { width: 1280, height: 900 }],
    ]) {
      await page.emulateMedia({ colorScheme });
      await page.setViewportSize(viewport);
      await button.waitFor({ state: 'visible' });
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'Stop review overflows viewport');
    }
    await form.getByRole('checkbox').check();
    let sends = 0;
    await page.route('**/remote/deployment/create', async route => {
      sends++;
      try { await route.fetch({ maxRetries: 0 }); }
      finally { await route.abort('connectionclosed'); }
    });
    await Promise.all([
      page.waitForEvent('requestfailed', r => r.method() === 'POST' && new URL(r.url()).pathname === '/remote/deployment/create'),
      button.click({ noWaitAfter: true }),
    ]);
    assert.equal(sends, 1);
    await page.unroute('**/remote/deployment/create');
    // Recreate the UI handler and reopen its filesystem intent store. This is
    // synthetic cold reopen, not a real Brine/agent process-death claim.
    const reopened = await page.request.post(`${base}/fixture/reopen`);
    assert.equal(reopened.status(), 204);
    let recoveryPosts = 0;
    page.on('request', r => { if (r.method() === 'POST' && new URL(r.url()).pathname.startsWith('/remote/deployment')) recoveryPosts++; });
    await page.goto(`${base}/remote/deployment?host=demo`);
    const recover = page.getByRole('link', { name: `Recover exact request ${id}`, exact: true });
    assert.equal(new URL(await recover.getAttribute('href'), base).href, statusURL.href);
    const response = page.waitForResponse(r => r.url() === statusURL.href && r.request().isNavigationRequest());
    await recover.click();
    assert.equal((await response).request().method(), 'GET');
    await page.getByText('State succeeded · Effects complete', { exact: false }).waitFor();
    assert.equal(recoveryPosts, 0, 'exact recovery lookup sent a mutation');
    await page.emulateMedia({ colorScheme: 'dark' });
    await page.setViewportSize({ width: 1280, height: 900 });
    const fence = page.locator('form[action="/remote/deployment/recover"]');
    await fence.getByRole('checkbox').check();
    await fence.getByRole('button', { name: 'Check and fence request', exact: true }).click();
    await page.getByText('State succeeded · Effects complete', { exact: false }).waitFor();
    assert.equal(recoveryPosts, 1, 'unexpected recovery send');
    console.log('Synthetic authenticated Stop: one confirmed send, hidden browser reply, cold-reopened intent, original status GET and explicit recovery without replay; mobile/light and desktop/dark exercised.');
  } finally { await browser.close(); }
})().catch(error => { console.error(error.message); process.exitCode = 1; });
