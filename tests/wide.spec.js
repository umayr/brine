const { test, expect } = require('@playwright/test');

// A wide desktop window: the bar and the page share their sides, lists and charts
// grow. The stacks are cmd/brine-fixture's;
// nothing here reaches an engine.
const stacks = process.env.BRINE_FIXTURE_BASE_URL;

const sideways = page => page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);

// Where the bar's and the page's contents begin and end.
const edges = page => page.evaluate(() => {
  const bar = document.querySelector('.ui-shell'), main = document.querySelector('.ui-app-main');
  const inner = el => {
    const box = el.getBoundingClientRect(), style = getComputedStyle(el);
    return [box.left + parseFloat(style.paddingLeft), box.right - parseFloat(style.paddingRight)];
  };
  return {
    bar: inner(bar), main: inner(main),
    brand: document.querySelector('.ui-shell-brand').getBoundingClientRect().left,
    last: document.querySelector('.ui-shell-right').getBoundingClientRect().right,
    widest: Math.max(...[...main.children].map(c => c.getBoundingClientRect().right)),
  };
});

test.describe('stacks', () => {
  test.skip(!stacks, 'Fixture required');

  for (const width of [1440, 2170, 3840]) {
    test(`the bar and the page share their sides (${width}px)`, async ({ page }) => {
      await page.setViewportSize({ width, height: 1000 });
      for (const path of ['/', '/stacks', '/containers', '/images']) {
        await page.goto(stacks + path);
        await expect(page.locator('.ui-app-main > *').first()).toBeVisible();
        const at = await edges(page);
        expect(at.main, path).toEqual(at.bar);
        expect(Math.abs(at.brand - at.main[0]), path).toBeLessThanOrEqual(1);
        expect(Math.abs(at.last - at.main[1]), path).toBeLessThanOrEqual(1);
        expect(Math.abs(at.widest - at.main[1]), `${path} fills the frame`).toBeLessThanOrEqual(1);
        // The frame stops at 2200px and is centred from there.
        expect(at.main[1] - at.main[0], path).toBeLessThanOrEqual(2201);
        expect(Math.abs(at.main[0] - (width - at.main[1])), path).toBeLessThanOrEqual(1);
      }
    });
  }

  test('nothing scrolls sideways from a phone to a 4K screen', async ({ page }) => {
    test.setTimeout(90000);
    for (const path of ['/', '/stacks', '/stacks/observability', '/containers', '/images', '/stacks/new', '/stacks/observability/edit']) {
      await page.setViewportSize({ width: 390, height: 900 });
      await page.goto(stacks + path);
      for (const width of [390, 680, 1024, 1440, 1441, 1700, 2170, 3840]) {
        await page.setViewportSize({ width, height: 900 });
        await expect.poll(() => sideways(page), `${path} at ${width}`).toBeLessThanOrEqual(0);
      }
    }
  });
});
