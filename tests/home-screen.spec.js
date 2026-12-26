const { test, expect } = require('@playwright/test');

// Brine opened from a phone's home screen fills it, notch and home bar included.
const base = process.env.BRINE_LOCAL_DEPLOY_BASE_URL;
const signedIn = process.env.BRINE_UPDATE_BASE_URL;
test.skip(!base, 'Requires the local deploy fixture');

const upright = { size: { width: 390, height: 844 }, insets: { top: 47, bottom: 34, left: 0, right: 0 } };
const turned = { size: { width: 844, height: 390 }, insets: { top: 0, bottom: 21, left: 47, right: 47 } };

async function hold(page, { size, insets }) {
  await page.setViewportSize(size);
  const session = await page.context().newCDPSession(page);
  await session.send('Emulation.setSafeAreaInsetsOverride', { insets });
}
const box = locator => locator.evaluate(el => el.getBoundingClientRect().toJSON());
// How far below the end of the page's content its own padding reaches, scrolled to the end.
const roomUnder = page => page.locator('#main-content').evaluate(el => {
  window.scrollTo(0, document.documentElement.scrollHeight);
  return parseFloat(getComputedStyle(el).paddingBottom);
});

for (const colorScheme of ['dark', 'light']) {
  test.describe(colorScheme, () => {
    test.use({ colorScheme, hasTouch: true });

    test('upright, the header, the bar and the end of a page keep clear', async ({ page }) => {
      await hold(page, upright);
      await page.goto(new URL('/', base).href);
      const { top, bottom } = upright.insets;
      expect((await box(page.locator('.ui-shell-brand'))).top).toBeGreaterThanOrEqual(top);
      expect((await box(page.locator('.ui-shell-search'))).top).toBeGreaterThanOrEqual(top);
      const bar = page.locator('.ui-bar:visible');
      for (const link of await bar.locator('> *').all()) expect((await box(link)).bottom).toBeLessThanOrEqual(upright.size.height - bottom);
      expect(await roomUnder(page)).toBeGreaterThanOrEqual((await box(bar)).height);
      // The status bar takes the header's colour.
      const panel = await page.evaluate(() => getComputedStyle(document.documentElement).getPropertyValue('--surface-panel').trim());
      await expect(page.locator('meta[name="theme-color"]')).toHaveAttribute('content', panel);

      await page.locator('[data-sheet="places-sheet"]').click();
      expect((await box(page.locator('#places-sheet [data-sheet-close]'))).bottom).toBeLessThanOrEqual(upright.size.height - bottom);
    });

    test('turned, nothing is under the notch and the end of a page clears the home bar', async ({ page }) => {
      await hold(page, turned);
      await page.goto(new URL('/settings', base).href);
      const { left, right, bottom } = turned.insets;
      for (const part of ['.ui-shell-brand', '.ui-shell-search', '#main-content h1']) {
        const at = await box(page.locator(part).first());
        expect(at.left).toBeGreaterThanOrEqual(left);
        expect(at.right).toBeLessThanOrEqual(turned.size.width - right);
      }
      expect(await roomUnder(page)).toBeGreaterThan(bottom);
    });

    test('the sign-in card keeps clear', async ({ page }) => {
      await hold(page, upright);
      await page.goto(new URL('/login', signedIn).href);
      const card = await box(page.locator('.login-card'));
      expect(card.top).toBeGreaterThanOrEqual(upright.insets.top);
      expect(card.bottom).toBeLessThanOrEqual(upright.size.height - upright.insets.bottom);
      await hold(page, turned);
      const turnedCard = await box(page.locator('.login-card'));
      expect(turnedCard.left).toBeGreaterThanOrEqual(turned.insets.left);
      await expect(page.locator('meta[name="theme-color"]')).toHaveAttribute('content', /^#[0-9a-f]{6}$/);
    });
  });
}
