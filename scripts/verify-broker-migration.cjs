// Runs only against the isolated Go test HTTP harness, with a fake Dill and synthetic references.
const assert = require('node:assert/strict');
const { chromium } = require(process.env.BRINE_BROKER_BROWSER_MODULE);
(async () => {
  const browser = await chromium.launch({ headless: true });
  try {
    const [base, theme, width, out] = process.argv.slice(2);
    const context = await browser.newContext({ viewport: { width: Number(width), height: 1100 } });
    await context.addInitScript(t => localStorage.setItem('theme', t), theme);
    const login = await context.request.post(base + '/login', { maxRedirects: 0, form: { user: 'admin', password: 'test-only-password' } });
    assert.equal(login.status(), 303);
    const page = await context.newPage();
    page.setDefaultTimeout(8000);
    await page.goto(base + '/stacks/demo');
    await page.locator('[data-stack-tab="Variables"]').click();
    const section = page.locator('#broker-migration');
    await section.getByRole('heading', { name: 'Retired secret broker', exact: true }).waitFor();
    await section.getByText('older secret generations go away', { exact: false }).waitFor();
    assert.ok(await section.getByText('db-password', { exact: true }).isVisible());
    assert.ok(await section.getByText('would remove demo_web', { exact: false }).isVisible());
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1), 'page scrolls sideways');
    await section.scrollIntoViewIfNeeded();
    await page.screenshot({ path: out + '-review.png' });
    const submit = section.getByRole('button', { name: 'Remove containers and migrate', exact: true });
    await submit.click({ trial: true });
    await section.getByLabel('Type demo to remove its containers and migrate', { exact: false }).fill('dem');
    await submit.click();
    await section.getByText('Type the stack name exactly', { exact: false }).waitFor();
    await section.getByLabel('Type demo to remove its containers and migrate', { exact: false }).fill('demo');
    await submit.click();
    await section.getByText('Migrated.', { exact: false }).waitFor();
    assert.equal(await section.locator('form').count(), 0, 'the migration form remains after success');
    assert.equal(await section.locator('input').count(), 0, 'the typed name remains after success');
    assert.equal(await section.getByText('still uses the retired secret broker', { exact: false }).count(), 0, 'the broker header remains after success');
    assert.ok(!(await page.content()).includes('synthetic-secret-value'));
    await page.screenshot({ path: out + '-done.png' });
  } finally {
    await browser.close();
  }
})().catch(e => { console.error(e); process.exitCode = 1; });
