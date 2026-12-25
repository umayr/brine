const { test, expect } = require('@playwright/test');
const base = process.env.BRINE_FIXTURE_BASE_URL;
const bigBase = process.env.BRINE_BIG_FIXTURE_BASE_URL;
const at = path => new URL(path, base).href;

test('the way out of the editor is said beside it, and works', async ({ page }) => {
  await page.goto(at('/stacks/observability/edit'));
  const editor = page.locator('.cm-content').first();
  await editor.focus();
  await expect(editor).toHaveAccessibleDescription('Esc then Tab leaves the editor');
  await expect(page.locator('.ed-keys').first()).toContainText('Esc then Tab leaves the editor');
  await page.keyboard.press('Tab');
  await expect(editor).toBeFocused();
  await page.keyboard.press('Escape');
  await page.keyboard.press('Tab');
  await expect(editor).not.toBeFocused();
});

test('replicas are in the order of their numbers', async ({ page }) => {
  await page.goto(new URL('/containers', bigBase).href);
  const names = page.locator('#containers-body [data-inventory-row] a', { hasText: /^worker-\d+$|-worker-\d+$/ });
  await expect(names.first()).toBeAttached();
  const numbers = (await names.allTextContents()).map(name => Number(name.match(/\d+$/)[0]));
  expect(numbers.length).toBeGreaterThan(9);
  // Those with a problem come first; each part is in order.
  const falls = numbers.filter((n, i) => i > 0 && n < numbers[i - 1]).length;
  expect(falls).toBeLessThanOrEqual(3);
  expect(numbers.join(' ')).toContain('9 10');
});

test('at 390 px nothing to tap is lower than 24 px', async ({ browser }) => {
  const page = await browser.newPage({ viewport: { width: 390, height: 844 } });
  for (const path of ['/', '/stacks/observability', '/stacks/observability?tab=logs', '/containers/grafana', '/settings/git']) {
    await page.goto(at(path));
    await page.waitForLoadState('networkidle');
    const low = await page.locator('summary, .stack-panel-toggle, .ui-meta-toggle').evaluateAll(all =>
      all.filter(el => el.checkVisibility() && el.getBoundingClientRect().height < 24).map(el => el.textContent.trim()));
    expect(low, path).toEqual([]);
  }
  await page.close();
});

test('a filter box shows the focus ring of every other control', async ({ page }) => {
  await page.goto(at('/containers'));
  // The box comes with the list, which is read after the page.
  await page.waitForLoadState('networkidle');
  const box = page.locator('.ui-filter').first();
  await box.locator('input').focus();
  await expect(box).toHaveCSS('outline-style', 'solid');
  await expect(box).toHaveCSS('outline-width', '2px');
});

test('after an action by keyboard the focus is on the row that was drawn again', async ({ page }) => {
  let stopped = false;
  await page.route('**/web/containers/*/stop*', route => { stopped = true; return route.fulfill({ status: 200, body: '' }); });
  await page.route('**/web/stacks/observability/containers', async route => {
    const answer = await route.fetch();
    const body = await answer.text();
    // The first row's container is stopped: Start is all it offers.
    await route.fulfill({ response: answer, body: stopped ? body.replace(/<button[^>]*\/restart"[^>]*>Restart<\/button>/, '').replace(/\/stop"([^>]*)>Stop</, '/start"$1>Start<') : body });
  });
  await page.goto(at('/stacks/observability'));
  const row = page.locator('#stack-containers [data-ct-row]').first();
  await row.getByRole('button', { name: 'Stop' }).focus();
  await page.keyboard.press('Enter');
  await expect(row.getByRole('button', { name: 'Start' })).toBeFocused();
  // By mouse the row does not take the focus, which would hold back the next reads.
  await page.locator('#stack-containers [data-ct-row]').nth(1).getByRole('button', { name: 'Restart' }).click();
  await expect.poll(() => page.evaluate(() => document.getElementById('stack-containers').contains(document.activeElement))).toBe(false);
  await page.unrouteAll({ behavior: 'ignoreErrors' });
});
