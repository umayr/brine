const { test, expect } = require('@playwright/test');

const local = process.env.BRINE_FIXTURE_BASE_URL;
const retired = process.env.BRINE_RETIRED_FIXTURE_BASE_URL;
const password = process.env.BRINE_VISUAL_PASSWORD;

async function signIn(page, base) {
  await page.goto(new URL('/login', base).href);
  await page.getByLabel('Username').fill('admin');
  await page.getByLabel('Password').fill(password);
  await page.getByRole('button', { name: /sign in|log in/i }).click();
  await expect(page).toHaveURL(new URL('/', base).href);
}

async function noHorizontalOverflow(page) {
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
  expect(overflow).toBeLessThanOrEqual(0);
}

test.describe('local only', () => {
  test.skip(!local, 'Read-only fixture required');

  test('lists the local target, reachable', async ({ page }) => {
    await page.goto(local + '/targets');
    await expect(page.getByRole('heading', { name: 'Targets', level: 1 })).toBeVisible();
    const nav = page.getByRole('navigation', { name: 'Main navigation', exact: true });
    await expect(nav.getByRole('link', { name: 'Targets', exact: true })).toHaveAttribute('aria-current', 'page');
    const rows = page.locator('tr[data-row]');
    await expect(rows).toHaveCount(1);
    await expect(rows.first()).toContainText('Local');
    await expect(rows.first()).toContainText('docker');
    await expect(rows.first().locator('.ui-badge')).toHaveText('Reachable');
    await expect(rows.first()).toContainText('Configured only; target negotiation and readiness not established');
    await expect(page.getByRole('link', { name: 'Pair target' })).toHaveCount(0);
    await expect(page.getByText('Other machines are paired with Brine')).toBeVisible();
  });

  test('g t and the palette reach Targets from anywhere', async ({ page }) => {
    await page.goto(local + '/images');
    await page.keyboard.press('g');
    await page.keyboard.press('t');
    await expect(page).toHaveURL(local + '/targets');
    await page.goto(local + '/');
    await page.keyboard.press('ControlOrMeta+k');
    await page.locator('#palette-input').fill('targets');
    await page.keyboard.press('Enter');
    await expect(page).toHaveURL(local + '/targets');
  });

  test('Enter on the selected row opens local containers', async ({ page }) => {
    await page.goto(local + '/targets');
    await page.keyboard.press('j');
    await expect(page.locator('tr[data-row]').first()).toHaveAttribute('aria-selected', 'true');
    await page.keyboard.press('Enter');
    await expect(page).toHaveURL(local + '/containers');
  });
});

test.describe('old HTTPS targets', () => {
  test.skip(!retired || !password, 'Requires the synthetic old-targets fixture');

  test('Targets lists only the local engine, and Hosts lists each old target for re-pairing', async ({ page }) => {
    await signIn(page, retired);
    await page.goto(retired + '/targets');
    await expect(page.locator('tr[data-row]')).toHaveCount(1);
    await expect(page.locator('tr[data-row]').first()).toHaveAttribute('id', 'target-local');
    await page.goto(retired + '/hosts');
    await expect(page.getByText('Pairing is off')).toBeVisible();
    await expect(page.getByRole('button', { name: 'Add host' })).toHaveCount(0);
    const section = page.locator('#retired-targets');
    await expect(section.getByRole('heading', { name: 'Old HTTPS targets' })).toBeVisible();
    await expect(section.locator('#retired-targets-unreadable')).toHaveCount(0);
    const row = name => section.locator('tbody tr', { hasText: name });
    await expect(section.locator('tbody tr')).toHaveCount(3);
    await expect(row('edge-https')).toContainText('Not used');
    await expect(row('edge-https')).toContainText('Re-pair with the new agent');
    await expect(row('edge-https')).toContainText('1 recorded request, all resolved');
    await expect(row('old-ssh')).toContainText('SSH entry from an older release');
    // Nothing about an old target can be changed here, and it has no page.
    await expect(section.locator('button, form, input')).toHaveCount(0);
    expect((await page.request.get(retired + '/hosts/edge-https')).status()).toBe(404);
    for (const path of ['/remote', '/remote/inventory?host=edge-https', '/remote/deployment']) {
      expect((await page.request.get(retired + path)).status(), path).toBe(404);
    }
  });

  for (const theme of ['dark', 'light']) {
    for (const width of [1440, 390]) {
      test(`Hosts with old targets fits at ${width}px in ${theme} mode`, async ({ browser }) => {
        const context = await browser.newContext({ viewport: { width, height: 900 } });
        await context.addInitScript(value => localStorage.setItem('theme', value), theme);
        const page = await context.newPage();
        await signIn(page, retired);
        await page.goto(retired + '/hosts');
        await expect(page.locator('html')).toHaveAttribute('data-theme', theme);
        await expect(page.locator('#retired-targets tbody tr').first()).toBeVisible();
        await noHorizontalOverflow(page);
        await context.close();
      });
    }
  }

  // Changes the fixture: edge-app is no longer bound afterwards.
  test('a stack bound to an old target is released with its typed name, deploying nothing', async ({ browser }) => {
    const context = await browser.newContext({ viewport: { width: 390, height: 900 } });
    const page = await context.newPage();
    await signIn(page, retired);
    const applies = [];
    page.on('request', r => { if (r.method() === 'POST' && /\/host\/(plan|apply)|\/deploy/.test(r.url())) applies.push(r.url()); });
    await page.goto(retired + '/stacks/edge-app');
    const box = page.locator('#stack-retired-target');
    await expect(box).toContainText('Bound to an old HTTPS target that Brine no longer uses');
    await expect(box).toContainText('edge-https');
    await noHorizontalOverflow(page);
    const confirm = box.getByLabel(/Type edge-app to release the binding/);
    await confirm.fill('edge');
    await box.getByRole('button', { name: 'Release the binding' }).click();
    await expect(box.locator('#stack-retired-target-result')).toContainText('Type the stack name exactly');
    await confirm.fill('edge-app');
    await box.getByRole('button', { name: 'Release the binding' }).click();
    await expect(page.locator('#stack-released-target')).toContainText('Released from the old HTTPS target edge-https');
    await expect(page.locator('#stack-retired-target')).toHaveCount(0);
    expect(applies).toEqual([]);
    await context.close();
  });
});
