const { test, expect } = require('@playwright/test');
const { stackPath, webStackPath } = require('./helpers/stack.cjs');
const base = process.env.BRINE_FIXTURE_BASE_URL;
const bigBase = process.env.BRINE_BIG_FIXTURE_BASE_URL;
const at = path => new URL(path, base).href;

test('the way out of the editor is said beside it, and works', async ({ page }) => {
  await page.goto(at(`${stackPath('observability')}/edit`));
  const editor = page.locator('.cm-content').first();
  await expect(editor).toHaveAccessibleDescription('Esc then Tab leaves the editor');
  // Said to who came by keyboard, not to who clicked.
  const way = page.locator('.ed-leave').first();
  await editor.click();
  await expect(way).toBeHidden();
  await page.getByRole('button', { name: 'Add file' }).focus();
  await page.keyboard.press('Tab');
  await expect(editor).toBeFocused();
  await expect(way).toHaveText('Esc then Tab leaves the editor');
  await page.keyboard.press('Tab');
  await expect(editor).toBeFocused();
  await page.keyboard.press('Escape');
  await page.keyboard.press('Tab');
  await expect(editor).not.toBeFocused();
});

test('replicas are in the order of their numbers', async ({ page }) => {
  await page.goto(new URL('/containers', bigBase).href);
  const names = page.locator('#containers-body [data-inventory-row] .ui-lines-says b', { hasText: /^worker-\d+$|-worker-\d+$/ });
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
  for (const path of ['/', stackPath('observability'), `${stackPath('observability')}?tab=logs`, '/containers/grafana', '/settings/git']) {
    await page.goto(at(path));
    await page.waitForLoadState('networkidle');
    const low = await page.locator('summary, .stack-panel-toggle, .ui-opens').evaluateAll(all =>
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
  let answer;
  const answered = new Promise(resolve => { answer = resolve; });
  await page.route('**/web/containers/*/stop*', async route => { await answered; stopped = true; return route.fulfill({ status: 200, body: '' }); });
  await page.route(`**${webStackPath('observability')}/containers`, async route => {
    const read = await route.fetch();
    const body = await read.text();
    // The first row's container is stopped: Start is all it offers.
    await route.fulfill({ response: read, body: stopped ? body.replace(/<button[^>]*\/restart"[^>]*>Restart<\/button>/, '').replace(/aria-label="Stop ([^>]*)\/stop"([^>]*)>Stop</, 'aria-label="Start $1/start"$2>Start<') : body });
  });
  await page.goto(at(stackPath('observability')));
  await page.waitForLoadState('networkidle');
  const row = page.locator('#stack-containers [data-row]').first();
  await row.getByRole('button', { name: 'Stop' }).focus();
  const button = await row.getByRole('button', { name: 'Stop' }).elementHandle();
  await page.keyboard.press('Enter');
  // The list is read again before the engine has answered, which draws the button anew. The button that waits has lost
  // the focus, or the list would not be read.
  await expect.poll(() => page.evaluate(() => document.activeElement === document.body)).toBe(true);
  await page.evaluate(() => document.getElementById('stack-containers-refresh').click());
  await expect.poll(() => button.evaluate(el => el.isConnected)).toBe(false);
  answer();
  await expect(row.getByRole('button', { name: 'Start' })).toBeFocused();
  // By mouse the row does not take the focus, which would hold back the next reads.
  await page.locator('#stack-containers [data-row]').nth(1).getByRole('button', { name: 'Restart' }).click();
  await expect.poll(() => page.evaluate(() => document.getElementById('stack-containers').contains(document.activeElement))).toBe(false);
  await page.unrouteAll({ behavior: 'ignoreErrors' });
});

test('a failed action is said even if the list was drawn again meanwhile', async ({ page }) => {
  let answer;
  const answered = new Promise(resolve => { answer = resolve; });
  await page.route('**/web/containers/*/stop*', async route => { await answered; return route.fulfill({ status: 409, contentType: 'text/plain', body: 'The stack is busy.' }); });
  await page.goto(at(stackPath('observability')));
  await page.waitForLoadState('networkidle');
  const button = await page.locator('#stack-containers [data-row]').first().getByRole('button', { name: 'Stop' }).elementHandle();
  await button.click();
  await page.evaluate(() => document.getElementById('stack-containers-refresh').click());
  await expect.poll(() => button.evaluate(el => el.isConnected)).toBe(false);
  answer();
  await expect(page.locator('#stack-container-action-result')).toContainText('The stack is busy.');
});
