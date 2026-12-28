const { test, expect } = require('@playwright/test');
const { focusNext } = require('./focus-traversal');
const { stackPath, webStackPath } = require('./helpers/stack.cjs');
const base = process.env.BRINE_FIXTURE_BASE_URL;
// A checkout with something to commit.
const pushBase = process.env.BRINE_LOCAL_DEPLOY_BASE_URL;

test('the Git Push dialog skips its invisible backdrop in the tab order', async ({ page }, testInfo) => {
  await page.goto(new URL(`${stackPath('repo')}?tab=compose`, pushBase).href);
  const opener = page.getByRole('button', { name: 'Commit and push', exact: true });
  await opener.focus();
  await page.keyboard.press('Enter');
  const dialog = page.getByRole('dialog', { name: 'Commit and push', exact: true });
  await expect(dialog.getByRole('textbox', { name: 'Commit message', exact: true })).toBeFocused();
  await expect(dialog.getByRole('button', { name: 'Commit and push', exact: true })).toBeEnabled();
  await focusNext(page, testInfo);
  await expect(dialog.getByRole('button', { name: 'Cancel', exact: true })).toBeFocused();
  await focusNext(page, testInfo);
  await expect(dialog.getByRole('button', { name: 'Commit and push', exact: true })).toBeFocused();
  await focusNext(page, testInfo);
  await expect(dialog.getByRole('button', { name: 'Close dialog', exact: true })).not.toBeFocused();
  await page.keyboard.press('Escape');
  await expect(dialog).toBeHidden();
  await expect(opener).toBeFocused();
});

for (const failure of ['network', 'http']) {
  test(`Git pull reports an unconfirmed outcome on ${failure} failure`, async ({ page }, testInfo) => {
    await page.setViewportSize({ width: 390, height: 850 });
    let requests = 0;
    await page.route(`**${webStackPath('repo')}/git/pull`, route => {
      requests++;
      return failure === 'network' ? route.abort() : route.fulfill({ status: 503, body: 'not a trusted diagnostic' });
    });
    await page.goto(new URL(`${stackPath('repo')}?tab=compose`, pushBase).href);
    const pull = page.getByRole('button', { name: 'Pull latest' });
    await pull.focus();
    await page.keyboard.press('Enter');
    const result = page.locator('#git-result');
    await expect(result).toHaveAttribute('role', 'status');
    await expect(result).toContainText('Pull outcome could not be confirmed');
    await expect(result).toContainText('Inspect the working tree and revision before retrying');
    expect(requests).toBe(1);
    const push = page.getByRole('button', { name: 'Commit and push', exact: true }).first();
    // The page puts in the button again after a pull, so one look can miss it.
    await expect(async () => {
      const box = await push.boundingBox();
      expect(box).not.toBeNull();
      expect(box.x + box.width).toBeLessThanOrEqual(390);
    }).toPass({ timeout: 5000 });
    expect(await page.locator('.git-source-grid').evaluate(el => el.scrollWidth <= el.clientWidth)).toBe(true);
    await page.screenshot({ path: testInfo.outputPath('git-pull-uncertain.png') });
  });
}

test('Git pull shows progress, prevents repeat while in flight, then displays the response', async ({ page }) => {
  let release, started, requests = 0;
  const waiting = new Promise(resolve => { release = resolve; });
  const start = new Promise(resolve => { started = resolve; });
  await page.route(`**${webStackPath('media')}/git/pull`, async route => {
    requests++; started(); await waiting;
    await route.fulfill({ status: 200, contentType: 'text/html', body: '<div>Already up to date (synthetic)</div>' });
  });
  await page.goto(new URL(`${stackPath('media')}?tab=compose`, base).href);
  const pull = page.getByRole('button', { name: 'Pull latest' });
  await pull.click(); await start;
  await expect(pull).toBeDisabled();
  await expect(page.locator('#git-result')).toContainText('Pulling Git source');
  await pull.evaluate(el => el.click());
  expect(requests).toBe(1);
  release();
  await expect(page.locator('#git-result')).toContainText('Already up to date (synthetic)');
  await expect(pull).toBeEnabled();
});

test('completed Git pull can report an unavailable revision without replay', async ({ page }) => {
  let posts = 0;
  await page.route(`**${webStackPath('media')}/git/pull`, route => {
    expect(route.request().method()).toBe('POST');
    posts++;
    return route.fulfill({ contentType: 'text/html', body: '<div class="ui-alert ui-alert-unknown">Git pull completed, but the current revision is unavailable. Inspect the working tree and revision before deploying.</div>' });
  });
  await page.goto(new URL(`${stackPath('media')}?tab=compose`, base).href);
  const pull = page.getByRole('button', { name: 'Pull latest' });
  await pull.focus();
  await page.keyboard.press('Enter');
  const result = page.getByRole('status').and(page.locator('#git-result'));
  await expect(result).toContainText('Git pull completed, but the current revision is unavailable.');
  await expect(result).toContainText('Inspect the working tree and revision before deploying.');
  await expect(result).not.toContainText(/failed|retry|now at/i);
  await expect(pull).toBeEnabled();
  expect(posts).toBe(1);
});

test('Git settings have labelled inputs', async ({ page }, testInfo) => {
  await page.goto(new URL(`${stackPath('media')}?tab=compose`, base).href);
  const disclosure = page.locator('#git-source-panel summary', { hasText: 'Git settings' });
  await expect(disclosure).toHaveAccessibleName('Git settings');
  await disclosure.focus();
  await page.keyboard.press('Enter');
  await expect(disclosure).toBeFocused();
  await focusNext(page, testInfo);
  await expect(page.getByRole('textbox', { name: 'Branch', exact: true })).toBeFocused();
  for (const name of ['Branch', 'Folder', 'Poll interval']) await expect(page.getByRole('textbox', { name, exact: true })).toBeVisible();
});

test('after a pull the files and the header are read again', async ({ page }) => {
  await page.route(`**${webStackPath('media')}/git/pull`, route => route.fulfill({ status: 200, contentType: 'text/html', body: '<div>Pulled (synthetic)</div>' }));
  // The page is read again at its path; the tab in the address stays behind.
  const url = new URL(stackPath('media'), base).href;
  await page.goto(url + '?tab=compose');
  // What the server draws after the pull.
  await page.route(url, async route => {
    const response = await route.fetch();
    const body = (await response.text())
      .replace('class="language-pkl">', 'class="language-pkl">// pulled\n')
      .replace('<dt>Deployed</dt>', '<dt>Deployed, read again</dt>');
    return route.fulfill({ response, body });
  });
  await page.getByRole('button', { name: 'Pull latest' }).click();
  const code = page.locator('.pk-panel:visible');
  await expect(code).toContainText('// pulled');
  await expect(code.locator('.ui-code-line').first()).toContainText('// pulled');
  await expect(page.locator('#stack-deploy-facts')).toContainText('read again');
  await expect(page.locator('#git-result')).toContainText('Pulled (synthetic)');
});

test("the answers about the remote's version take the focus", async ({ page }) => {
  const button = (path, name) => `<button type="button" hx-post="${webStackPath('media')}/git/${path}" hx-target="#git-result" hx-swap="innerHTML" hx-disabled-elt="this">${name}</button>`;
  const answer = body => route => route.fulfill({ status: 200, contentType: 'text/html', body });
  await page.route(`**${webStackPath('media')}/git/pull`, answer(button('remote', "Use the remote's version")));
  await page.route(`**${webStackPath('media')}/git/remote`, answer(button('remote/apply', 'Replace this checkout')));
  await page.route(`**${webStackPath('media')}/git/remote/apply`, answer('<p>Replaced (synthetic)</p>'));
  await page.goto(new URL(`${stackPath('media')}?tab=compose`, base).href);
  await page.getByRole('button', { name: 'Pull latest' }).click();
  const result = page.locator('#git-result');
  for (const name of ["Use the remote's version", 'Replace this checkout']) {
    await result.getByRole('button', { name }).focus();
    // htmx binds swapped buttons as it settles.
    await expect(result).not.toHaveClass(/htmx-settling/);
    await page.keyboard.press('Enter');
    await expect(result).toBeFocused();
  }
  await expect(result).toContainText('Replaced (synthetic)');
});
