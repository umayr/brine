const { test, expect } = require('@playwright/test');
const { startScenarios } = require('./helpers/scenario-fixture.cjs');
const { testPort } = require('./helpers/ports.cjs');
const { stackPath } = require('./helpers/stack.cjs');

// A stack with several apps: each has its own link, behind one menu.
let fixtures;
test.describe.configure({ mode: 'serial' });
test.beforeAll(async () => { fixtures = await startScenarios({ apps: testPort(125) }); });
test.afterAll(() => fixtures?.stop());

const names = ['bazarr', 'radarr', 'sonarr'];
const opener = page => page.locator('[data-stack="media"] [data-stack-apps]');
const menu = page => page.getByRole('navigation', { name: 'Apps of media' });

async function open(page, path, view) {
  if (view) await page.context().addCookies([{ name: `brine-view-${path === '/' ? 'dashboard' : 'stacks'}`, value: view, url: fixtures.urls.apps }]);
  await page.goto(fixtures.urls.apps + path);
}

async function insideWindow(page) {
  const box = await menu(page).boundingBox();
  const { width, height } = page.viewportSize();
  expect(box.x).toBeGreaterThanOrEqual(0);
  expect(box.y).toBeGreaterThanOrEqual(0);
  expect(box.x + box.width).toBeLessThanOrEqual(width);
  expect(box.y + box.height).toBeLessThanOrEqual(height);
}

test('the table of the Dashboard opens a menu of apps by mouse, and keeps the row where it is', async ({ page }) => {
  await open(page, '/', 'table');
  await expect(opener(page)).toHaveText('3 apps');
  await opener(page).click();
  await expect(menu(page)).toBeVisible();
  await expect(menu(page).locator('b')).toHaveText(names);
  await expect(menu(page).getByRole('link').first()).toHaveAttribute('href', 'http://media.example.test:6767');
  await insideWindow(page);
  // A press on the menu that is on no link does not open the stack.
  await menu(page).click({ position: { x: 3, y: 3 } });
  await expect(page).toHaveURL(fixtures.urls.apps + '/');
  await page.getByRole('heading', { level: 1 }).click();
  await expect(menu(page)).toBeHidden();
  await expect(page.locator('[data-stack="observability"] [data-stack-address]')).toHaveText('grafana.example.test');
});

for (const view of ['table', 'list']) {
  test(`the menu of the ${view} is used with the keyboard`, async ({ page }) => {
    await open(page, '/', view);
    await opener(page).focus();
    await page.keyboard.press('Enter');
    const links = menu(page).getByRole('link');
    for (const [key, at] of [['ArrowDown', 0], ['ArrowDown', 1], ['ArrowUp', 0], ['ArrowUp', 2], ['ArrowDown', 0], ['End', 2], ['Home', 0]]) {
      await page.keyboard.press(key);
      await expect(links.nth(at)).toBeFocused();
    }
    await page.keyboard.press('Escape');
    await expect(menu(page)).toBeHidden();
    await expect(opener(page)).toBeFocused();
  });
}

test('the menu of a long list moves no row', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 800 });
  await open(page, '/stacks', 'list');
  await expect(opener(page)).toBeVisible();
  // Enough rows for several columns, with the menu's row at the foot of one.
  await page.evaluate(() => {
    const media = document.querySelector('[data-stack="media"]');
    for (let i = 0; i < 15; i++) {
      const row = document.createElement('li');
      row.className = 'ui-row ui-item';
      row.textContent = 'filler';
      if (i < 3) media.before(row); else media.parentElement.append(row);
    }
  });
  const rows = () => page.locator('.ui-item').evaluateAll(items => items.map(item => { const at = item.getBoundingClientRect(); return [at.x, at.y]; }));
  const before = await rows();
  await opener(page).click();
  await expect(menu(page)).toBeVisible();
  expect(await rows()).toEqual(before);
  const button = await opener(page).boundingBox(), box = await menu(page).boundingBox();
  expect(Math.abs(box.x + box.width - (button.x + button.width))).toBeLessThan(2);
  expect(box.y).toBeGreaterThanOrEqual(button.y + button.height);
  await insideWindow(page);
});

// Through a proxy a published port is text, as the proxy's name is not the app's.
const proxied = { 'X-Forwarded-Proto': 'https' };

test('the port of a stack without an address says whose it is', async ({ page }) => {
  await page.setExtraHTTPHeaders(proxied);
  await open(page, '/stacks', 'table');
  const port = page.locator('[data-stack="homepage"] [data-stack-port]');
  await expect(port).toHaveText(':8080');
  await port.hover();
  await expect(page.getByRole('tooltip')).toHaveText(/^Port on \S/);
  await page.mouse.move(0, 0);
  await expect(page.getByRole('tooltip')).toBeHidden();
  // The focus of the keyboard shows it too.
  await page.locator('#stack-open-homepage').focus();
  for (let i = 0; i < 4 && !(await port.evaluate(el => el === document.activeElement)); i++) await page.keyboard.press('Tab');
  await expect(port).toBeFocused();
  await expect(page.getByRole('tooltip')).toHaveText(/^Port on \S/);
});

test('a tap on the port says whose it is and stays on the page', async ({ browser }) => {
  const context = await browser.newContext({ hasTouch: true, isMobile: true, viewport: { width: 900, height: 900 }, extraHTTPHeaders: proxied });
  const page = await context.newPage();
  await open(page, '/stacks', 'table');
  await page.locator('[data-stack="homepage"] [data-stack-port]').tap();
  await expect(page.getByRole('tooltip')).toHaveText(/^Port on \S/);
  await expect(page).toHaveURL(/\/stacks$/);
  await context.close();
});

test('a service finds its stack, in the filter and in the search', async ({ page }) => {
  await open(page, '/stacks', 'list');
  const shown = page.locator('[data-stack]:visible');
  for (const words of ['sonarr', 'radarr.example.test', 'indexer']) {
    await page.locator('input[data-filter]').fill(words);
    await expect(shown).toHaveCount(1);
    await expect(shown).toHaveAttribute('data-stack', 'media');
  }
  await page.keyboard.press('ControlOrMeta+k');
  await page.getByRole('combobox').fill('sonarr.example');
  await expect(page.getByRole('option', { name: /^media/ })).toBeVisible();
});

test('a phone opens the app, or the menu, from the end of the row', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await open(page, '/', 'list');
  await expect(page.locator('[data-stack="observability"] [data-stack-address]')).toHaveAttribute('href', 'https://grafana.example.test');
  await opener(page).click();
  await expect(menu(page).locator('b')).toHaveText(names);
  await insideWindow(page);
  await page.keyboard.press('Escape');
  await expect(opener(page)).toBeFocused();
});

test('o opens the one app of a stack', async ({ page }) => {
  await open(page, stackPath('observability'));
  await page.context().route('https://grafana.example.test/**', route => route.fulfill({ body: 'the app' }));
  const popup = page.waitForEvent('popup');
  await page.keyboard.press('o');
  await expect(await popup).toHaveURL('https://grafana.example.test/');
});

test('i opens the details of a stack and closes them', async ({ page }) => {
  await open(page, stackPath('observability'));
  const facts = page.locator('#stack-facts');
  await expect(facts).toBeHidden();
  await page.keyboard.press('i');
  await expect(facts).toBeVisible();
  await page.keyboard.press('i');
  await expect(facts).toBeHidden();
});

test('a phone on Stacks, which is a table, has the sign at the end of the row', async ({ page }) => {
  await page.setExtraHTTPHeaders(proxied);
  await page.setViewportSize({ width: 390, height: 844 });
  await open(page, '/stacks');
  const app = page.locator('[data-stack="observability"] [data-stack-address]');
  await expect(app).toBeVisible();
  expect((await app.boundingBox()).width).toBeLessThanOrEqual(44);
  await expect(page.locator('[data-stack="homepage"] [data-stack-port]')).toBeHidden();
  await opener(page).click();
  await expect(menu(page).locator('b')).toHaveText(names);
  await insideWindow(page);
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
});

for (const width of [1440, 390]) {
  test(`the stack's page links each app at ${width} px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 844 });
    await open(page, stackPath('media'));
    for (const name of names) await expect(page.locator(`#container-media-${name} [data-service-address]`)).toBeVisible();
    await expect(page.locator('#container-media-indexer [data-service-port]')).toHaveText(':9117');
    // The mark stands beside the name, with the address close under it or on its line.
    const middle = async (part) => { const box = await page.locator('#container-media-radarr').locator(part).first().boundingBox(); return box.y + box.height / 2; };
    const name = await middle('b');
    expect(Math.abs(await middle('.ui-mark') - name)).toBeLessThanOrEqual(3);
    const under = await middle('[data-service-address]') - name;
    if (width === 390) expect(under).toBeGreaterThan(16);
    expect(under).toBeLessThanOrEqual(width === 390 ? 36 : 3);
    const button = page.locator('#stack-apps-button');
    await expect(button).toHaveText('3 apps');
    await button.click();
    await expect(menu(page).locator('b')).toHaveText(names);
    await insideWindow(page);
    await page.keyboard.press('Escape');
    await expect(menu(page)).toBeHidden();
    await button.blur();
    await page.keyboard.press('o');
    await expect(menu(page)).toBeVisible();
    await expect(button).toBeFocused();
    await page.keyboard.press('ArrowDown');
    await expect(menu(page).getByRole('link').first()).toBeFocused();
    await page.keyboard.press('Escape');
    await expect(button).toBeFocused();
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
  });
}
