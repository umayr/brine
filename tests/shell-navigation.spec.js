const { test, expect } = require('@playwright/test');
const { focusNext } = require('./focus-traversal');
const base = process.env.BRINE_FIXTURE_BASE_URL;
test.skip(!base, 'Read-only fixture required');

// Tab until the element has the focus: the bar is at the end of the page.
async function tabTo(page, testInfo, target) {
  for (let i = 0; i < 80 && !(await target.evaluate(el => el === document.activeElement)); i++) await focusNext(page, testInfo);
  await expect(target).toBeFocused();
}

test('mobile Settings is discoverable in the named main navigation landmark', async ({ page }, testInfo) => {
  await page.setViewportSize({ width: 320, height: 850 });
  await page.goto(base + '/settings');
  const landmark = page.getByRole('navigation', { name: 'Main navigation', exact: true });
  const more = landmark.getByRole('button', { name: 'More', exact: true });
  await expect(more).toBeVisible();
  await expect(more).toHaveAttribute('aria-current', 'true');
  await tabTo(page, testInfo, more);
  await page.keyboard.press('Enter');
  const settings = page.getByRole('dialog', { name: 'More pages' }).getByRole('link', { name: 'Settings', exact: true });
  await expect(settings).toHaveAttribute('aria-current', 'page');
  await expect(settings).toHaveAttribute('href', '/settings');
  await tabTo(page, testInfo, settings);
  const bar = await landmark.boundingBox();
  const box = await more.boundingBox();
  expect(box.x).toBeGreaterThanOrEqual(bar.x - 1);
  expect(box.x + box.width).toBeLessThanOrEqual(bar.x + bar.width + 1);
});

test('mobile More sheet lists Building blocks and Networks and volumes and closes with Escape', async ({ page }, testInfo) => {
  await page.setViewportSize({ width: 320, height: 850 });
  await page.goto(base + '/recipes');
  const more = page.getByRole('navigation', { name: 'Main navigation' }).getByRole('button', { name: 'More' });
  await expect(page.getByRole('navigation', { name: 'More navigation' })).toHaveCount(0);
  await expect(page.getByRole('navigation', { name: 'Other pages' })).toHaveCount(0);
  const sheet = page.getByRole('dialog', { name: 'More pages' });
  await expect(sheet).toBeHidden();
  await more.focus();
  await page.keyboard.press('Enter');
  const recipes = sheet.getByRole('link', { name: 'Building blocks', exact: true });
  await expect(recipes).toBeVisible();
  await expect(recipes).toHaveAttribute('aria-current', 'page');
  await expect(recipes).toHaveAttribute('href', '/recipes');
  await expect(sheet.getByRole('link', { name: 'Networks and volumes', exact: true })).toHaveAttribute('href', '/resources');
  const box = await sheet.boundingBox();
  expect(box.x).toBeGreaterThanOrEqual(0);
  expect(box.x + box.width).toBeLessThanOrEqual(320);
  await tabTo(page, testInfo, recipes);
  await page.keyboard.press('Escape');
  await expect(more).toBeFocused();
  await expect(sheet).toBeHidden();
});

test('mobile navigation shows the current section on arrival without moving focus', async ({ page }, testInfo) => {
  await page.setViewportSize({ width: 320, height: 850 });
  await page.goto(base + '/containers');
  const nav = page.getByRole('navigation', { name: 'Main navigation' });
  const current = nav.getByRole('link', { name: 'Containers', exact: true });
  await expect(current).toHaveAttribute('aria-current', 'page');
  await expect.poll(async () => {
    const bar = await nav.boundingBox();
    const link = await current.boundingBox();
    return link.x >= bar.x - 1 && link.x + link.width <= bar.x + bar.width + 1;
  }).toBe(true);
  expect(await page.evaluate(() => [window.scrollX, window.scrollY])).toEqual([0, 0]);
  await expect(page.locator('body')).toBeFocused();
  await focusNext(page, testInfo);
  await expect(page.getByRole('link', { name: 'Skip to main content' })).toBeFocused();
});

for (const width of [390, 1440]) {
  test(`keyboard skip link reaches main content at ${width}px`, async ({ page }, testInfo) => {
    await page.setViewportSize({ width, height: 850 });
    await page.goto(base + '/stacks');
    await focusNext(page, testInfo);
    const skip = page.getByRole('link', { name: 'Skip to main content' });
    await expect(skip).toBeFocused();
    const box = await skip.boundingBox();
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(width);
    await page.screenshot({ path: testInfo.outputPath('skip-link.png') });
    await page.keyboard.press('Enter');
    await expect(page.locator('main')).toBeFocused();
    await expect(page.getByRole('navigation', { name: 'Main navigation' })).toBeVisible();
    await expect(page.getByRole('link', { name: 'Stacks', exact: true })).toHaveAttribute('aria-current', 'page');
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBeTruthy();
  });
}
