const { test, expect } = require('@playwright/test');
const { startScenarios } = require('./helpers/scenario-fixture.cjs');
const { testPort } = require('./helpers/ports.cjs');

let fixtures;
test.beforeAll(async () => { fixtures = await startScenarios({ busy: testPort(117) }); });
test.afterAll(() => fixtures?.stop());

test('one tooltip: keyboard focus shows it at once, Escape closes it and nothing else, hover shows it after a moment', async ({ page }) => {
  await page.goto(fixtures.urls.busy + '/attention');
  const tip = page.getByRole('tooltip');
  await expect(tip).toHaveCount(0);
  const pill = page.locator('#attention-pill');
  await expect(pill).toHaveAttribute('data-count', '2');
  await page.locator('.ui-shell-nav a').last().focus();
  for (let i = 0; i < 4 && !(await pill.evaluate(el => el === document.activeElement)); i++) await page.keyboard.press('Tab');
  await expect(pill).toBeFocused();
  await expect(tip).toHaveText('2 need attention');
  await expect(pill).toHaveAttribute('aria-describedby', 'ui-tipbox');
  // Escape on a child page would also go back; with a tooltip open it only closes the tooltip.
  await page.keyboard.press('Escape');
  await expect(tip).toHaveCount(0);
  await expect(pill).not.toHaveAttribute('aria-describedby', /.*/);
  await expect(page).toHaveURL(fixtures.urls.busy + '/attention');
  // Focus that comes back after a press says nothing.
  await pill.evaluate(el => el.blur());
  await page.keyboard.press('Enter');
  await pill.evaluate(el => el.focus());
  await expect(pill).toBeFocused();
  await expect(tip).toHaveCount(0);
  await pill.evaluate(el => el.blur());
  await pill.hover();
  await expect(tip).toHaveText('2 need attention');
  await page.mouse.move(0, 400);
  await expect(tip).toHaveCount(0);
});

test('on a touch screen a tap on the words of a notice opens the reason, not the row', async ({ browser }) => {
  const context = await browser.newContext({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true });
  const page = await context.newPage();
  await page.goto(fixtures.urls.busy + '/');
  const alert = page.getByRole('list', { name: 'What needs you' }).locator('.ui-alert').first();
  await alert.locator('.ui-opens').tap();
  await expect(alert.locator('.ui-alert-more')).toContainText('Exited');
  await expect(page).toHaveURL(fixtures.urls.busy + '/');
  await context.close();
});
