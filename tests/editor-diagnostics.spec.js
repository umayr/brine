const { test, expect } = require('@playwright/test');
const { stackPath, webStackPath } = require('./helpers/stack.cjs');

test('editor keeps in-flight diagnostics and formatting tied to the submitted draft', async ({ page }) => {
  await page.goto(new URL(`${stackPath('observability')}/edit`, process.env.BRINE_FIXTURE_BASE_URL).href);
  const editor = page.locator('.cm-content');
  await expect(editor).toBeVisible();
  let release;
  await page.route(`**${webStackPath('observability')}/validate`, async route => {
    await new Promise(resolve => { release = resolve; });
    await route.fulfill({status: 200, contentType: 'text/html', body: '<div>No problems</div>'});
  });
  await page.locator('#validate-btn').click();
  await expect(page.locator('#edit-result')).toHaveText('Validating…');
  await expect(page.locator('#validate-btn')).toBeDisabled();
  await editor.click(); await page.keyboard.type('new');
  release();
  await expect(page.locator('#edit-result')).toHaveText('Text changed, not validated');
  await page.route(`**${webStackPath('observability')}/fmt`, async route => {
    await new Promise(resolve => { release = resolve; });
    await route.fulfill({status: 200, contentType: 'text/plain', body: 'formatted'});
  });
  release = null;
  await page.locator('#fmt-btn').click();
  await expect(page.locator('#edit-result')).toHaveText('Formatting…');
  await editor.click(); await page.keyboard.type('later');
  release();
  await expect(page.locator('#edit-result')).toHaveText('Text changed, not formatted');
  await expect(editor).toContainText('later');
});

test('successful format is source data, marks draft dirty, and diagnostics become stale on edit', async ({ page }) => {
  await page.goto(new URL(`${stackPath('observability')}/edit`, process.env.BRINE_FIXTURE_BASE_URL).href);
  const source = '<div id="edit-result" hx-swap-oob="innerHTML"><img src=x onerror="window.injected=true"></div>';
  await page.route(`**${webStackPath('observability')}/fmt`, route => route.fulfill({ status: 200, contentType: 'text/plain', body: source }));
  await page.locator('#fmt-btn').click();
  await expect(page.locator('.cm-content')).toHaveText(source);
  await expect(page.locator('#editor-dirty')).toBeVisible();
  await expect(page.locator('#edit-result')).toHaveText('Formatted');
  await expect(page.locator('#edit-result img')).toHaveCount(0);
  expect(await page.evaluate(() => window.injected)).toBeUndefined();
  await page.route(`**${webStackPath('observability')}/validate`, route => route.fulfill({ status: 200, contentType: 'text/html', body: '<div>No problems</div>' }));
  await page.locator('#validate-btn').click();
  await expect(page.locator('#edit-result')).toHaveText('No problems');
  await page.locator('.cm-content').click(); await page.keyboard.type('x');
  await expect(page.locator('#edit-result')).toBeEmpty();
});

test('format errors are plain text and do not replace the draft', async ({ page }) => {
  await page.goto(new URL(`${stackPath('observability')}/edit`, process.env.BRINE_FIXTURE_BASE_URL).href);
  const editor = page.locator('.cm-content');
  const original = await editor.innerText();
  await page.route(`**${webStackPath('observability')}/fmt`, route => route.fulfill({ status: 422, contentType: 'text/plain', body: '<img src=x onerror="window.injected=true">\nline 2' }));
  await page.locator('#fmt-btn').click();
  await page.locator('#edit-result').getByRole('button', { name: 'Not formatted' }).press('Enter');
  await expect(page.locator('#edit-result').getByText('<img src=x')).toBeVisible();
  await expect(page.locator('#edit-result')).toContainText('line 2');
  await expect(page.locator('#edit-result img')).toHaveCount(0);
  expect(await editor.innerText()).toBe(original);
  expect(await page.evaluate(() => window.injected)).toBeUndefined();
});

test('save preserves newer edits and serializes editor operations', async ({ page }) => {
  await page.goto(new URL(`${stackPath('observability')}/edit`, process.env.BRINE_FIXTURE_BASE_URL).href);
  const editor = page.locator('.cm-content');
  await editor.click(); await page.keyboard.type('first');
  let release, saves = 0, validates = 0;
  await page.route(`**${webStackPath('observability')}/validate`, route => { validates++; return route.fulfill({status: 200, body: 'unexpected'}); });
  await page.route(`**${webStackPath('observability')}`, async route => {
    if (route.request().method() !== 'PUT') return route.continue();
    saves++;
    if (saves === 1) await new Promise(resolve => { release = resolve; });
    await route.fulfill({status: 200, headers: {'HX-Redirect': stackPath('observability')}, body: ''});
  });
  await page.locator('#editor-form button[type=submit]').click();
  await expect.poll(() => saves).toBe(1);
  await page.locator('#validate-btn').click();
  await page.keyboard.press('Control+s');
  await editor.click(); await page.keyboard.type('second');
  expect(validates).toBe(0); expect(saves).toBe(1);
  release();
  await expect(page.locator('#edit-result')).toHaveText('Earlier text saved');
  await expect(page.locator('#editor-dirty')).toBeVisible();
  await page.locator('#editor-form button[type=submit]').click();
  await expect.poll(() => saves).toBe(2);
  await expect(page).toHaveURL(/\/stacks\/local\/observability$/);
});

test('a disconnected save announces an unconfirmed outcome and keeps the focused draft', async ({ page }) => {
  const url = new URL(`${stackPath('observability')}/edit`, process.env.BRINE_FIXTURE_BASE_URL);
  const file = 'modules/settings & local.pkl';
  url.searchParams.set('file', file);
  await page.goto(url.href);
  const editor = page.locator('.cm-content');
  await editor.focus();
  await page.keyboard.press('End');
  await page.keyboard.type(' + 1');
  const draft = await page.locator('#pkl-editor').inputValue();
  await expect(page.locator('#editor-dirty')).toBeVisible();

  const saves = [];
  await page.route(`**${webStackPath('observability')}`, route => {
    const request = route.request();
    if (request.method() !== 'PUT') return route.continue();
    saves.push(new URLSearchParams(request.postData()));
    return route.abort('failed');
  });
  await page.keyboard.press('Control+s');
  await expect.poll(() => saves.length).toBe(1);
  await expect(page.locator('#edit-result[role="status"]')).toContainText('Save not confirmed');
  expect(saves[0].get('active_file')).toBe(file);
  expect(saves[0].get('pkl_content')).toBe(draft);
  expect(saves).toHaveLength(1);
  await expect(page).toHaveURL(url.href);
  await expect(editor).toBeFocused();
  await expect(page.locator('#pkl-editor')).toHaveValue(draft);
  await expect(page.locator('#editor-dirty')).toBeVisible();
});

for (const [button, request] of [['#validate-btn', 'validate'], ['#fmt-btn', 'fmt']]) {
  test(`a keyboard save during ${request} is sent at once and stops it`, async ({ page }) => {
    await page.goto(new URL(`${stackPath('observability')}/edit`, process.env.BRINE_FIXTURE_BASE_URL).href);
    const editor = page.locator('.cm-content');
    await editor.click(); await page.keyboard.type('draft');
    const draft = await page.locator('#pkl-editor').inputValue();
    let started = false;
    const saves = [];
    // Never answered: only the save can end it.
    await page.route(`**${webStackPath('observability')}/${request}`, () => { started = true; });
    await page.route(`**${webStackPath('observability')}`, route => {
      if (route.request().method() !== 'PUT') return route.continue();
      saves.push(new URLSearchParams(route.request().postData()));
      return route.abort('failed');
    });
    await page.locator(button).click();
    await expect.poll(() => started).toBe(true);
    await editor.focus();
    await page.keyboard.press('Control+s');
    await expect.poll(() => saves.length).toBe(1);
    expect(saves[0].get('pkl_content')).toBe(draft);
    await expect(page.locator('#edit-result')).toContainText('Save not confirmed');
    await expect(page.locator(button)).toBeEnabled();
  });
}

test('a keyboard save before the editor has loaded is sent once it has', async ({ page }) => {
  let load;
  await page.route('**/static/vendor/editor.js*', async route => {
    await new Promise(resolve => { load = resolve; });
    await route.continue();
  });
  const saves = [];
  await page.route(`**${webStackPath('observability')}`, route => {
    if (route.request().method() !== 'PUT') return route.continue();
    saves.push(new URLSearchParams(route.request().postData()));
    return route.abort('failed');
  });
  await page.goto(new URL(`${stackPath('observability')}/edit`, process.env.BRINE_FIXTURE_BASE_URL).href, { waitUntil: 'commit' });
  await expect.poll(() => Boolean(load)).toBe(true);
  const source = page.locator('#pkl-editor');
  await source.click(); await page.keyboard.type('early');
  const draft = await source.inputValue();
  await page.keyboard.press('Control+s');
  expect(saves).toHaveLength(0);
  load();
  await expect.poll(() => saves.length).toBe(1);
  expect(saves[0].get('pkl_content')).toBe(draft);
  await expect(page.locator('.cm-content')).toContainText('early');
});
