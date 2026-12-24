const { test, expect } = require('@playwright/test');

const base = process.env.BRINE_DEPLOYED_FIXTURE_BASE_URL;
const password = process.env.BRINE_VISUAL_PASSWORD;

test.skip(!base, 'Deployed-revision fixture required');

// One sign-in for the whole file: the fixture throttles repeated logins.
let state;
test.beforeAll(async ({ browser }) => {
  if (!base) return;
  const context = await browser.newContext();
  await signIn(await context.newPage());
  state = await context.storageState();
  await context.close();
});
test.beforeEach(async ({ context }) => { if (state) await context.addCookies(state.cookies); });

async function signIn(page) {
  await page.goto(new URL('/login', base).href);
  await page.getByLabel('Username').fill('admin');
  await page.getByLabel('Password').fill(password);
  await page.getByRole('button', { name: /sign in|log in/i }).click();
  await expect(page).toHaveURL(new URL('/', base).href);
}

async function noOverflow(page) {
  expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
}

const deployed = page => page.locator('#stack-deployed');
const ahead = page => page.locator('#stack-ahead');

test.describe('deployed revision on the stack status line', () => {
  test('deployed and current: names the revision and nothing is ahead', async ({ page }) => {
    await page.goto(base + '/stacks/observability');
    await expect(deployed(page)).toHaveText(/^deployed r3/);
    await expect(deployed(page)).toHaveAttribute('data-deployed', 'deployed');
    await expect(deployed(page).locator('time[data-relative]')).toHaveText(/ago/);
    await deployed(page).locator('time[data-relative]').focus();
    await expect(deployed(page).locator('.exact-time')).toContainText('UTC');
    await expect(ahead(page)).toHaveCount(0);
  });

  test('source ahead of the deployed revision links to Plan', async ({ page }) => {
    await page.goto(base + '/stacks/homepage');
    await expect(deployed(page)).toHaveText(/^deployed r2/);
    await expect(ahead(page)).toContainText('r4 not deployed');
    await ahead(page).getByRole('button', { name: 'Plan' }).click();
    await expect(page.getByRole('tab', { name: 'Plan', exact: true })).toHaveAttribute('aria-selected', 'true');
    await expect(page.locator('#panel-Plan')).toBeVisible();
  });

  test('the ahead link works from the keyboard', async ({ page }) => {
    await page.goto(base + '/stacks/homepage');
    await ahead(page).getByRole('button', { name: 'Plan' }).focus();
    await page.keyboard.press('Enter');
    await expect(page.getByRole('tab', { name: 'Plan', exact: true })).toHaveAttribute('aria-selected', 'true');
  });

  test('an unknown deploy outcome never advances the marker', async ({ page }) => {
    await page.goto(base + '/stacks/mailer');
    await expect(deployed(page)).toHaveAttribute('data-deployed', 'unknown');
    await expect(deployed(page)).toContainText('deployed revision unknown');
    await expect(page.locator('#stack-deployed-note')).toContainText('unknown outcome');
    await expect(deployed(page)).not.toContainText(/deployed r\d/);
    await expect(ahead(page)).toHaveCount(0);
  });

  test('never deployed says so', async ({ page }) => {
    await page.goto(base + '/stacks/archive');
    await expect(deployed(page)).toHaveText('never deployed');
    await expect(ahead(page)).toHaveCount(0);
  });

  test('a failed deploy keeps the previous marker and the failure stays visible', async ({ page }) => {
    await page.goto(base + '/stacks/billing');
    await expect(deployed(page)).toHaveText(/^deployed r1/);
    await expect(ahead(page)).toContainText('r2 not deployed');
    await expect(page.locator('#stack-news')).toContainText(/Last \w+( \w+)?: /);
    await expect(page.locator('#stack-news')).toContainText('failed', { ignoreCase: true });
    await page.locator('#stack-details summary').click();
    await expect(page.locator('#stack-deploy-facts')).toContainText('last deploy failed');
  });

  test('a running deploy is shown as in progress, with the old revision as secondary text', async ({ page }) => {
    await page.goto(base + '/stacks/rollout');
    await expect(deployed(page)).toHaveAttribute('data-deployed', 'progress');
    await expect(deployed(page)).toContainText('deploy in progress');
    await expect(deployed(page)).not.toContainText('deployed r2');
    await expect(page.locator('#stack-deployed-note')).toHaveText('last deployed r2');
  });

  test('unretained edits after the deployed revision are not called deployed', async ({ page }) => {
    await page.goto(base + '/stacks/search');
    await expect(deployed(page)).toHaveText(/^deployed r2/);
    await expect(ahead(page)).toContainText('unretained edits not deployed');
  });

  test('Git stacks make no claim about a retained revision', async ({ page }) => {
    await page.goto(base + '/stacks/media');
    await expect(deployed(page)).toHaveCount(0);
  });

  test('History marks only the deployed revision', async ({ page }) => {
    await page.goto(base + '/stacks/homepage?tab=history');
    const rows = page.locator('#stack-source-history tbody tr');
    await expect(rows).toHaveCount(4);
    await expect(page.locator('.ui-history-deployed')).toHaveCount(1);
    await expect(rows.filter({ hasText: 'r2' }).locator('.ui-history-deployed')).toHaveText('deployed');
    await expect(rows.filter({ hasText: 'r4' }).locator('.ui-history-deployed')).toHaveCount(0);
    await expect(rows.first()).toContainText('latest');
  });

  test('History marks nothing when the deploy outcome is unknown', async ({ page }) => {
    await page.goto(base + '/stacks/mailer?tab=history');
    await expect(page.locator('#stack-source-history tbody tr')).toHaveCount(2);
    await expect(page.locator('.ui-history-deployed')).toHaveCount(0);
  });
});

test.describe('restart counts', () => {
  test('the Containers page shows counts, a real zero, and not-reported as a dash', async ({ page }) => {
    await page.goto(base + '/containers');
    await expect(page.getByRole('columnheader', { name: 'Restarts' })).toBeVisible();
    const row = name => page.locator('#containers-body tr', { has: page.getByRole('link', { name, exact: true }) });
    await expect(row('prometheus').locator('[data-col="restarts"]')).toHaveText('12');
    await expect(row('grafana').locator('[data-col="restarts"]')).toHaveText('0');
    await expect(row('sonarr').locator('[data-col="restarts"]')).toHaveText('41');
    await expect(row('jellyfin').locator('[data-col="restarts"]')).toHaveText('—');
    await expect(row('jellyfin').locator('[data-col="restarts"] [title]')).toHaveAttribute('title', 'Restart count not reported');
  });

  test('the Restarts column can be hidden from the Columns menu', async ({ page }) => {
    await page.goto(base + '/containers');
    await page.getByText('Columns', { exact: true }).click();
    await page.locator('[data-col-toggle="restarts"]').uncheck();
    await expect(page.getByRole('columnheader', { name: 'Restarts' })).toBeHidden();
  });

  test('the stack Overview tells a count, a real zero, and not-reported apart', async ({ page }) => {
    const name = (service) => page.locator('#stack-containers').getByRole('link', { name: service, exact: true });
    await page.goto(base + '/stacks/observability');
    await expect(name('prometheus')).toHaveAttribute('data-tip', /Restarts: 12$/);
    await expect(name('grafana')).toHaveAttribute('data-tip', /Restarts: 0$/);
    await page.goto(base + '/stacks/media');
    await expect(name('jellyfin')).toHaveAttribute('data-tip', /Restart count not reported$/);
  });

  test('attention adds the restart count to a restarting container', async ({ page }) => {
    await page.goto(base + '/attention');
    // The alert says the problem in words; the reported status and count are its tooltip, reached by keyboard too.
    const alert = page.locator('.attention-needs .ui-alert', { hasText: 'Restarting (2) 9 seconds ago · restarted 7 times' });
    await expect(alert.locator('.ui-alert-text > span:not(.sr-only)').first()).toBeVisible();
    await alert.locator('.ui-alert-text > b a').focus();
    await page.keyboard.press('Shift+Tab');
    await page.keyboard.press('Tab');
    await expect(page.getByRole('tooltip')).toContainText('Restarting (2) 9 seconds ago · restarted 7 times');
  });
});

for (const [colorScheme, viewport] of [['dark', { width: 1440, height: 900 }], ['light', { width: 1440, height: 900 }], ['dark', { width: 390, height: 844 }], ['light', { width: 390, height: 844 }]]) {
  test(`${colorScheme} ${viewport.width}px: status line, history and containers fit`, async ({ browser }) => {
    const context = await browser.newContext({ colorScheme, viewport, storageState: state });
    const page = await context.newPage();
    for (const path of ['/stacks/homepage', '/stacks/mailer', '/stacks/homepage?tab=history', '/stacks/homepage?tab=compose', '/containers']) {
      await page.goto(base + path);
      await expect(page.locator('html')).toHaveAttribute('data-theme', colorScheme);
      await expect(page.locator('#stack-head-name, #containers-body').first()).toBeVisible();
      await noOverflow(page);
    }
    await page.goto(base + '/stacks/homepage');
    await expect(ahead(page)).toBeVisible();
    await page.locator('#stack-details summary').click();
    await expect(deployed(page)).toBeVisible();
    await noOverflow(page);
    // Stack actions stay visible on narrow screens.
    await expect(page.getByRole('group', { name: 'Stack actions' }).getByRole('button', { name: 'Plan', exact: true })).toBeVisible();
    await context.close();
  });
}
