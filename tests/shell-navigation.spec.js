const { test, expect } = require('@playwright/test');
const { focusNext } = require('./focus-traversal');
const base = process.env.BRINE_FIXTURE_BASE_URL;
test.skip(!base, 'Read-only fixture required');

test('mobile Settings is discoverable in the named main navigation landmark', async ({ page }, testInfo) => {
  await page.setViewportSize({ width: 320, height: 850 });
  await page.goto(base + '/settings');
  const landmark = page.getByRole('navigation', { name: 'Main navigation', exact: true });
  const settings = landmark.getByRole('link', { name: 'Settings', exact: true });
  await expect(settings).toBeVisible();
  await expect(settings).toHaveAttribute('aria-current', 'page');
  await expect(settings).toHaveAttribute('href', '/settings');
  // skip link, brand, Dashboard, Stacks, Containers, Images, Targets, Settings
  for (let i = 0; i < 8; i++) await focusNext(page, testInfo);
  await expect(settings).toBeFocused();
  const bar = await landmark.boundingBox();
  const box = await settings.boundingBox();
  expect(box.x).toBeGreaterThanOrEqual(bar.x - 1);
  expect(box.x + box.width).toBeLessThanOrEqual(bar.x + bar.width + 1);
});

test('mobile overflow menu lists Snippets and Networks & volumes and closes with Escape', async ({ page }, testInfo) => {
  await page.setViewportSize({ width: 320, height: 850 });
  await page.goto(base + '/recipes');
  const summary = page.locator('.ui-shell-more summary');
  await expect(page.getByRole('navigation', { name: 'More navigation' })).toHaveCount(0);
  const landmark = page.getByRole('navigation', { name: 'Other pages', exact: true });
  await expect(landmark).toBeHidden();
  await summary.focus();
  await page.keyboard.press('Enter');
  const snippets = landmark.getByRole('link', { name: 'Snippets', exact: true });
  await expect(snippets).toBeVisible();
  await expect(snippets).toHaveAttribute('aria-current', 'page');
  await expect(snippets).toHaveAttribute('href', '/recipes');
  await expect(landmark.getByRole('link', { name: 'Networks & volumes', exact: true })).toHaveAttribute('href', '/resources');
  const box = await landmark.boundingBox();
  expect(box.x).toBeGreaterThanOrEqual(0);
  expect(box.x + box.width).toBeLessThanOrEqual(320);
  await focusNext(page, testInfo);
  await expect(landmark.getByRole('link', { name: 'Activity', exact: true })).toBeFocused();
  await focusNext(page, testInfo);
  await expect(snippets).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(summary).toBeFocused();
  await expect(landmark).toBeHidden();
});

test('mobile navigation shows the current section on arrival without moving focus', async ({ page }, testInfo) => {
  await page.setViewportSize({ width: 320, height: 850 });
  await page.goto(base + '/images');
  const nav = page.getByRole('navigation', { name: 'Main navigation' });
  const current = nav.getByRole('link', { name: 'Images', exact: true });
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
