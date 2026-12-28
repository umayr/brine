const { test, expect } = require('@playwright/test');
const { stackPath, webStackPath } = require('./helpers/stack.cjs');

const base = process.env.BRINE_DEPLOYED_FIXTURE_BASE_URL;
const password = process.env.BRINE_VISUAL_PASSWORD;

test.skip(!base, 'Deployed-revision fixture required');

let state;
test.beforeAll(async ({ browser }) => {
  if (!base) return;
  const context = await browser.newContext();
  const page = await context.newPage();
  await page.goto(new URL('/login', base).href);
  await page.getByLabel('Username').fill('admin');
  await page.getByLabel('Password').fill(password);
  await page.getByRole('button', { name: /sign in|log in/i }).click();
  await expect(page).toHaveURL(new URL('/', base).href);
  state = await context.storageState();
  await context.close();
});
test.beforeEach(async ({ context }) => { if (state) await context.addCookies(state.cookies); });

const drift = page => page.locator('#stack-drift');

test.describe('drift on the stack page', () => {
  test('a stack that still runs its last deploy says nothing, and Refresh asks the host again', async ({ page }) => {
    const asked = [];
    page.on('request', r => { if (r.url().includes('/drift')) asked.push(r.url()); });
    await page.goto(base + stackPath('observability'));
    await expect(drift(page)).toHaveAttribute('data-drift', 'matches');
    await expect(drift(page)).toHaveText('');
    await page.locator('#stack-containers-refresh').click();
    await expect.poll(() => asked.filter(u => u.includes('fresh=1')).length).toBe(1);
    await expect(drift(page)).toHaveAttribute('data-drift', 'matches');
  });

  test('changed outside Brine names what Dill would change, beside a source change', async ({ page }) => {
    await page.goto(base + stackPath('homepage'));
    await expect(drift(page)).toHaveAttribute('data-drift', 'changed');
    await expect(drift(page)).toHaveAttribute('data-source', 'changed');
    await expect(page.locator('#panel-Overview').getByText('Changes not deployed')).toHaveCount(1);
    const note = page.locator('#stack-drift-note');
    await expect(note).toBeHidden();
    await drift(page).getByRole('button', { name: 'Changed outside Brine' }).press('Enter');
    await expect(note).toBeVisible();
    await expect(note.getByRole('listitem')).toHaveText(['container fixture-web: recreate (image)']);
    await expect(note).not.toContainText('example/web');
    await expect(drift(page).getByRole('button', { name: 'Plan' })).toBeVisible();
  });

  test('a refused check is unknown and says what to fix', async ({ page }) => {
    await page.goto(base + stackPath('search'));
    await expect(drift(page)).toHaveAttribute('data-drift', 'unknown');
    await expect(drift(page).locator('.ui-alert-unknown')).toContainText('Not compared with the last deploy');
    await expect(page.locator('#stack-drift-note')).toContainText('Give each secret a source');
    await expect(page.locator('#stack-drift-note')).toContainText('api-token (missing)');
  });

  test('nothing is compared while a deploy runs or its outcome is unknown, and the facts say so', async ({ page }) => {
    for (const [stack, why] of [['rollout', 'a deploy is running'], ['mailer', 'the last deploy has no final answer']]) {
      await page.goto(base + stackPath(stack));
      await expect(drift(page)).toHaveAttribute('data-drift', 'unchecked');
      await expect(drift(page)).toHaveText('');
      await page.locator('h1 .ui-opens').click();
      await expect(page.locator('#stack-drift-fact dd')).toHaveText('No: ' + why);
    }
    // Never deployed from Brine: nothing to compare with, nothing shown.
    await page.goto(base + stackPath('archive'));
    await expect(drift(page)).toHaveAttribute('data-drift', '');
    await expect(drift(page)).toHaveText('');
  });

  test('checks again under Live Updates, never more often than every 30 seconds, and not while off', async ({ page }) => {
    await page.clock.install();
    const asked = [];
    page.on('request', r => { if (r.url().includes(`${webStackPath('observability')}/drift`)) asked.push(r.url()); });
    await page.goto(base + stackPath('observability'));
    await expect(drift(page)).toHaveAttribute('data-drift', 'matches');
    expect(asked).toHaveLength(1);
    await page.clock.runFor(29000);
    expect(asked).toHaveLength(1);
    await page.clock.runFor(2000);
    await expect.poll(() => asked.length).toBe(2);
    await page.evaluate(() => localStorage.setItem('brine-live-updates', JSON.stringify({ enabled: false, interval: 5 })));
    await page.reload();
    await expect(drift(page)).toHaveAttribute('data-drift', 'matches');
    const before = asked.length;
    await page.clock.runFor(120000);
    expect(asked).toHaveLength(before);
  });

  test('fits a phone in both themes', async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    for (const theme of ['light', 'dark']) {
      await page.emulateMedia({ colorScheme: theme });
      await page.goto(base + stackPath('homepage'));
      await expect(drift(page)).toHaveAttribute('data-drift', 'changed');
      await drift(page).getByRole('button', { name: 'Changed outside Brine' }).click();
      expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
      await page.locator('#panel-Overview').screenshot({ path: test.info().outputPath(`drift-${theme}.png`) });
    }
  });
});
