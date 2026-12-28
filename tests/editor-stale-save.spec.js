const { test, expect } = require('@playwright/test');
const { stackPath, webStackPath } = require('./helpers/stack.cjs');

// The page is made to look stale by changing what it says it opened, so the
// fixture's files are left as they are.
test('a stale save keeps the text and offers to load or save over', async ({ page }) => {
  await page.goto(new URL(`${stackPath('observability')}/edit`, process.env.BRINE_FIXTURE_BASE_URL).href);
  const base = page.locator('#editor-form input[name=base]');
  const opened = await base.inputValue();
  expect(opened).toMatch(/^[0-9a-f]{64}$/);
  // The page opens with the cursor in the file.
  await expect(page.locator('.cm-content')).toBeFocused();
  await base.evaluate(el => { el.value = '0'.repeat(64); });
  // By keyboard: a click settles the cursor a moment later, maybe between keys.
  await page.locator('.cm-content').focus();
  await page.keyboard.press('ControlOrMeta+End');
  await page.keyboard.type('// draft ');
  await page.getByRole('button', { name: 'Save', exact: true }).click();
  const result = page.locator('#edit-result');
  const why = result.getByRole('button', { name: 'Not saved: file changed' });
  await expect(why).toBeVisible();
  await expect(result.getByRole('link', { name: 'Load the new one' })).toBeVisible();
  // The result area keeps raw output's line breaks; a notice must not keep its template's.
  expect(await why.evaluate(el => getComputedStyle(el).whiteSpace)).toBe('normal');
  await expect(page.locator('.cm-content')).toContainText('// draft');

  let sent;
  await page.route(`**${webStackPath('observability')}`, route => {
    sent = new URLSearchParams(route.request().postData());
    return route.fulfill({ status: 200, contentType: 'text/html', body: 'held' });
  });
  await result.locator('[data-save-over]').click();
  await expect(result).toHaveText('held');
  expect(sent.get('base')).toBe(opened);
  expect(sent.get('pkl_content')).toContain('// draft');
});

test('on a phone the buttons of a stale save stay above the bottom bar', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(new URL(`${stackPath('observability')}/edit`, process.env.BRINE_FIXTURE_BASE_URL).href);
  await page.locator('#editor-form input[name=base]').evaluate(el => { el.value = '0'.repeat(64); });
  await page.locator('.cm-content').focus();
  await page.keyboard.type('// draft ');
  await page.getByRole('button', { name: 'Save', exact: true }).click();
  const over = page.locator('#edit-result [data-save-over]');
  await expect(over).toBeVisible();
  // The check of the text answers later, under the notice.
  await expect(page.locator('.ed-said')).not.toBeEmpty();
  await page.waitForTimeout(500);
  await over.click({ trial: true, timeout: 2000 });
  const bar = await page.getByRole('group', { name: 'Editor actions' }).boundingBox();
  const box = await over.boundingBox();
  expect(box.y + box.height).toBeLessThanOrEqual(bar.y);
});
