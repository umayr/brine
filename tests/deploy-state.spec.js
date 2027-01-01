const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

const base = process.env.BRINE_DEPLOYED_FIXTURE_BASE_URL;
const password = process.env.BRINE_VISUAL_PASSWORD;

test.skip(!base, 'Deployed fixture required');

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

const ahead = page => page.locator('#stack-ahead');

test.describe('what the last deploy left', () => {
  test('source changed since the deploy links to Plan', async ({ page }) => {
    await page.goto(base + stackPath('homepage'));
    await expect(ahead(page)).toContainText('Changes not deployed');
    await ahead(page).getByRole('button', { name: 'Plan' }).click();
    await expect(page.getByRole('tab', { name: 'Plan', exact: true })).toHaveAttribute('aria-selected', 'true');
    await expect(page.locator('#panel-Plan')).toBeVisible();
  });

  test('the ahead link works from the keyboard', async ({ page }) => {
    await page.goto(base + stackPath('homepage'));
    await ahead(page).getByRole('button', { name: 'Plan' }).focus();
    await page.keyboard.press('Enter');
    await expect(page.getByRole('tab', { name: 'Plan', exact: true })).toHaveAttribute('aria-selected', 'true');
  });

  test('never deployed says so', async ({ page }) => {
    await page.goto(base + stackPath('archive'));
    await expect(ahead(page)).toHaveCount(0);
    // It opens where its source is read before the first Plan.
    await page.getByRole('tab', { name: 'Overview', exact: true }).click();
    await expect(page.locator('#stack-not-deployed')).toBeVisible();
    await expect(page.locator('#host-update-button')).toHaveAttribute('data-tip', 'Nothing to update: this stack was never deployed. Plan it first.');
  });

  test('a failed deploy is one line, and the source it did not deploy is not a second', async ({ page }) => {
    await page.goto(base + stackPath('billing'));
    const line = page.locator('#stack-deploy [data-host-record]');
    await expect(line).toHaveAttribute('data-level', 'wrong');
    await expect(ahead(page)).toHaveCount(0);
    await expect(page.locator('#stack-news [data-stack-news]')).toHaveCount(0);
    await line.getByRole('button', { name: 'Deploy failed' }).press('Enter');
    await expect(line.locator('[data-host-why]')).toBeVisible();
  });
});

test.describe('restart counts', () => {
  test('a container\'s page shows its count, a real zero, and none when it is not reported', async ({ page }) => {
    for (const [name, count] of [['prometheus', '12'], ['grafana', '0'], ['sonarr', '41'], ['jellyfin', '']]) {
      await page.goto(base + '/containers/' + name);
      await page.getByRole('heading', { level: 1 }).getByRole('button').click();
      await expect(page.locator('#container-details')).toContainText('ID');
      const restarts = page.locator('#container-details div', { has: page.getByText('Restarts', { exact: true }) });
      await (count ? expect(restarts.locator('dd')).toHaveText(count) : expect(restarts).toHaveCount(0));
    }
  });

  test('the stack Overview tells a count and not-reported, and leaves out a real zero', async ({ page }) => {
    const restarts = name => page.locator(`#container-${name}-more dt`, { hasText: 'Restarts' }).locator('..').locator('dd');
    await page.goto(base + stackPath('observability'));
    await expect(restarts('prometheus')).toHaveText('12');
    await expect(restarts('grafana')).toHaveCount(0);
    await page.goto(base + stackPath('media'));
    await expect(restarts('jellyfin')).toHaveText('Not reported');
  });

  test('attention adds the restart count to a restarting container', async ({ page }) => {
    await page.goto(base + '/attention');
    // The notice says the problem in words; the reported status and count open from them, by keyboard too.
    const alert = page.locator('.other-containers .ui-alert', { hasText: 'Restarting (2) 9 seconds ago · restarted 7 times' });
    await expect(alert.locator('.ui-alert-text span:not(.sr-only)').first()).toBeVisible();
    await alert.locator('.ui-alert-text b a').focus();
    await page.keyboard.press('Tab');
    await page.keyboard.press('Enter');
    await expect(alert.locator('.ui-alert-more:visible')).toContainText('Restarting (2) 9 seconds ago · restarted 7 times');
  });
});

for (const [colorScheme, viewport] of [['dark', { width: 1440, height: 900 }], ['light', { width: 1440, height: 900 }], ['dark', { width: 390, height: 844 }], ['light', { width: 390, height: 844 }]]) {
  test(`${colorScheme} ${viewport.width}px: status line, history and containers fit`, async ({ browser }) => {
    const context = await browser.newContext({ colorScheme, viewport, storageState: state });
    const page = await context.newPage();
    for (const path of [stackPath('homepage'), stackPath('mailer'), `${stackPath('homepage')}?tab=history`, `${stackPath('homepage')}?tab=compose`, '/containers']) {
      await page.goto(base + path);
      await expect(page.locator('html')).toHaveAttribute('data-theme', colorScheme);
      await expect(page.locator('#stack-head-name, #containers-body').first()).toBeVisible();
      await noOverflow(page);
    }
    await page.goto(base + stackPath('homepage'));
    await expect(ahead(page)).toBeVisible();
    await page.locator('h1 .ui-opens').click();
    await expect(page.locator('#stack-deploy-facts')).toBeVisible();
    await noOverflow(page);
    // Stack actions stay visible on narrow screens.
    await expect(page.getByRole('group', { name: 'Stack actions' }).getByRole('button', { name: 'Plan', exact: true })).toBeVisible();
    await context.close();
  });
}

for (const width of [1440, 390]) {
  test(`every notice has the same room around its mark, words and buttons: ${width}`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    const seen = [];
    for (const path of ['/', stackPath('homepage')]) {
      await page.goto(new URL(path, base).href);
      await expect(page.locator('.ui-alert').first()).toBeVisible();
      seen.push(...await page.locator('.ui-alert:visible:is(.ui-alert-wrong, .ui-alert-waiting, .ui-alert-info, .ui-alert-unknown)').evaluateAll(all => all.map(box => {
        const at = box.getBoundingClientRect(), mark = box.querySelector(':scope > .ui-mark').getBoundingClientRect();
        const range = document.createRange(); range.selectNodeContents(box.querySelector('.ui-alert-text'));
        const line = [...range.getClientRects()].find(r => r.width > 2);
        const buttons = [...box.querySelectorAll(':scope > .ui-alert-actions .ui-button')].filter(b => b.offsetParent).map(b => b.getBoundingClientRect()), button = buttons.at(-1);
        return { mark: mark.left - at.left, words: line.left - at.left, middle: mark.top + mark.height / 2 - at.top, height: button?.height, button: button && [button.top - at.top, at.right - button.right], between: buttons.slice(1).map((b, i) => b.left - buttons[i].right) };
      })));
    }
    expect(seen.length).toBeGreaterThan(2);
    for (const one of seen) {
      expect(one.mark).toBeCloseTo(12, 0);
      expect(one.words).toBeCloseTo(34, 0);
      expect(one.middle).toBeCloseTo(width > 680 ? 18 : 22, 0);
      if (one.button) for (const room of one.button) expect(room).toBeCloseTo(4, 0);
      expect(one.height ?? (width > 680 ? 28 : 36)).toBeCloseTo(width > 680 ? 28 : 36, 0);
      for (const room of one.between) expect(room).toBeCloseTo(8, 0);
    }
  });
}

test('an action in a notice has no line until it is pointed at, and is darker while pressed', async ({ page }) => {
  await page.goto(new URL('/', base).href);
  const action = page.locator('.ui-alerts > .ui-alert .ui-button').first();
  const look = () => action.evaluate(e => { const s = getComputedStyle(e); return { line: s.borderTopColor, fill: s.backgroundColor }; });
  await expect(action).toBeVisible();
  const rest = await look();
  expect(rest.line).toBe('rgba(0, 0, 0, 0)');
  await action.hover();
  const hover = await look();
  expect(hover.line).not.toBe(rest.line);
  expect(hover.fill).toBe(rest.fill);
  await page.mouse.down();
  expect((await look()).fill).not.toBe(rest.fill);
  await page.mouse.move(0, 0);
  await page.mouse.up();
});
