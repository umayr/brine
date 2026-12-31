const { test, expect } = require('@playwright/test');

// A person with Edit on one stack saves its files. Its own person, so what
// settings-people.spec.js counts stays as it is.
const people = process.env.BRINE_PEOPLE_BASE_URL;
const stack = '/stacks/local/wiki';
const access = '/settings/people/access?handle=sso%3Aeli';
// The stack is on Brine's own machine.
const warning = 'Edit reaches the whole host, and Brine itself. A recipe can mount any folder of ';

async function asOwner(browser) {
  const page = await (await browser.newContext()).newPage();
  await page.goto(`${people}/login?next=${encodeURIComponent(access)}`);
  // Where a provider is on, the password stands behind it.
  const more = page.locator('.login-more:not([open]) > summary');
  if (await more.count()) await more.click();
  await page.locator('#user').fill('admin');
  await page.locator('#password').fill('fixture-only-not-a-secret');
  await page.locator('#password').press('Enter');
  await page.waitForURL(url => url.pathname !== '/login');
  return page;
}

// The fixture's provider signs in whom the cookie names.
async function asEli(browser) {
  const context = await browser.newContext();
  await context.addCookies([{ name: 'fixture-person', value: 'eli', url: people }]);
  const page = await context.newPage();
  await page.goto(`${people}/login/oidc`);
  await page.waitForURL(url => url.origin === people && !url.pathname.startsWith('/login'));
  return page;
}

async function give(owner, level) {
  await owner.goto(people + access);
  const lines = owner.locator('[data-access-lines] [data-line]');
  if (!await lines.count()) {
    const open = owner.locator('[aria-controls="person-access"]');
    if (await open.count() && await owner.locator('#person-access').isHidden()) await open.click();
    await owner.locator('[data-access-add]').click();
  }
  await lines.nth(0).locator('[name="target"]').selectOption('stack:local/wiki');
  await lines.nth(0).locator('[name="level"]').selectOption(level);
  return lines.nth(0);
}

async function saveAccess(owner) {
  const saved = owner.waitForResponse(r => r.request().method() === 'POST');
  await owner.locator('#person-access button[type="submit"], #person-access .ui-save button').first().click();
  expect((await saved).status()).toBeLessThan(400);
  await owner.waitForLoadState();
}

// shots takes the page in both themes at both widths, and checks its width.
async function shots(page, name, ready) {
  for (const theme of ['light', 'dark']) {
    for (const width of [1440, 390]) {
      await page.setViewportSize({ width, height: 900 });
      await page.evaluate(value => localStorage.setItem('theme', value), theme);
      await page.reload();
      await ready();
      expect(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)).toBeLessThanOrEqual(0);
      await page.screenshot({ path: `.shots/edit-${name}-${theme}-${width}.png`, fullPage: true });
    }
  }
}

// asSeen takes a page that a reload would lose, in both themes at both widths.
async function asSeen(page, name) {
  for (const theme of ['light', 'dark']) {
    for (const width of [1440, 390]) {
      await page.setViewportSize({ width, height: 900 });
      await page.evaluate(value => window.setBrineTheme(value), theme);
      await page.screenshot({ path: `.shots/edit-${name}-${theme}-${width}.png` });
    }
  }
}

test('A person given Edit saves a file, and History names them', async ({ browser }) => {
  test.setTimeout(120_000);
  const owner = await asOwner(browser);
  let line = await give(owner, 'deploy');
  const warns = line.locator('[data-access-warns]');
  await expect(warns).toBeHidden();
  await line.locator('[name="level"]').selectOption('edit');
  await expect(warns).toContainText(warning);
  await line.locator('[name="target"]').selectOption('all');
  await expect(warns).toHaveText('Edit reaches the whole host, and Brine itself. A recipe can mount any of its folders.');
  await line.locator('[name="target"]').selectOption('stack:local/wiki');
  await expect(warns).toContainText(warning);
  await saveAccess(owner);
  line = owner.locator('[data-access-lines] [data-line]').nth(0);
  await expect(line.locator('[name="level"]')).toHaveValue('edit');
  await expect(line.locator('[data-access-warns]')).toContainText(warning);
  await shots(owner, 'person', () => expect(owner.locator('[data-access-warns]')).toBeVisible());

  await owner.goto(people + stack);
  await owner.locator('[aria-controls="stack-facts"]').click();
  await owner.locator('[aria-controls="stack-access-more"]').click();
  await expect(owner.locator('#stack-access-more tr').filter({ has: owner.locator('a[href$="sso%3Aeli"]') })).toContainText('Edit');

  const eli = await asEli(browser);
  await eli.goto(people + stack);
  await expect(eli.locator('#panel-Variables')).toBeAttached();
  await shots(eli, 'stack', () => expect(eli.locator('#panel-Variables')).toBeAttached());
  await eli.goto(`${people}${stack}?tab=variables`);
  await shots(eli, 'variables', () => expect(eli.locator('#variables-shared-read')).toBeVisible());
  await eli.goto(`${people}${stack}/edit`);
  await eli.locator('.cm-content').focus();
  await eli.keyboard.press('ControlOrMeta+End');
  await eli.keyboard.type('\n// from eli');
  await expect(eli.locator('#editor-save')).toBeEnabled();
  await shots(eli, 'editor', () => expect(eli.locator('.cm-content')).toBeVisible());
  await eli.locator('.cm-content').focus();
  await eli.keyboard.press('ControlOrMeta+End');
  await eli.keyboard.type('\n// from eli');
  const saved = eli.waitForResponse(r => r.request().method() === 'PUT');
  await eli.locator('#editor-save').click();
  expect((await saved).ok()).toBe(true);
  await eli.waitForURL(`**${stack}`);
  await eli.goto(`${people}${stack}?tab=history`);
  await expect(eli.locator('#stack-host-history [data-version-newest]').locator('xpath=ancestor::section[1]')).toContainText(/Saved\s+newest\s+eli/);
  await shots(eli, 'history', () => expect(eli.locator('#stack-host-history [data-version-newest]')).toBeVisible());

  // Lowered while the editor is open: nothing is saved, and the text stays.
  await eli.goto(`${people}${stack}/edit`);
  await eli.locator('.cm-content').focus();
  await eli.keyboard.press('ControlOrMeta+End');
  await eli.keyboard.type('\n// kept');
  await give(owner, 'deploy');
  await saveAccess(owner);
  await eli.locator('#editor-save').click();
  await expect(eli.getByText('Not saved: you were signed out.')).toBeVisible();
  await expect(eli.locator('.cm-content')).toContainText('// kept');
  await eli.screenshot({ path: '.shots/edit-refused.png', fullPage: true });

  // The same on the Variables tab, whose forms are not htmx's.
  await give(owner, 'edit');
  await saveAccess(owner);
  const again = await asEli(browser);
  await again.goto(`${people}${stack}?tab=variables`);
  const added = again.locator('#variables .variables-add');
  await added.locator('[name="name"]').fill('GREETING');
  await added.locator('[name="value"]').fill('kept too');
  await give(owner, 'deploy');
  await saveAccess(owner);
  await added.locator('[name="value"]').press('Enter');
  await expect(again.getByText('Not saved: you were signed out.')).toBeVisible();
  await expect(added.locator('[name="name"]')).toHaveValue('GREETING');
  await expect(added.locator('[name="value"]')).toHaveValue('kept too');
  await again.screenshot({ path: '.shots/edit-refused-variables.png', fullPage: true });
});

// A session lost while something is typed: the page stays, says so on whichever
// tab is open, and nothing goes on waiting. For an owner as for anyone.
test('A lost session is said on every tab, and Plan stops planning', async ({ browser }) => {
  test.setTimeout(120_000);
  const owner = await asOwner(browser);
  await give(owner, 'edit');
  await saveAccess(owner);
  for (const signIn of [asOwner, asEli]) {
    const page = await signIn(browser);
    await page.goto(`${people}${stack}?tab=variables`);
    const value = page.locator('#variables .variables-add [name="value"]');
    await value.fill('typed and not saved');
    await page.locator('#tab-Overview').click();
    await page.context().clearCookies();
    await page.locator('#host-plan-button').click();
    const notice = page.locator('[data-signed-out]');
    await expect(notice).toBeVisible();
    await expect(page.locator('[data-host-plan-failed]')).toContainText('Nothing was sent.');
    await expect(page.locator('#plan-result .stack-loading')).toHaveCount(0);
    await expect(value).toHaveValue('typed and not saved');
    if (signIn === asEli) await asSeen(page, 'signed-out');
    await page.context().close();
  }
});

// The page can hold an alert of its own before the tab's refusal.
test('A refused variable says what the Variables tab answered', async ({ browser }) => {
  const page = await asOwner(browser);
  await page.goto(`${people}${stack}?tab=variables`);
  await page.route('**/variables', route => route.request().method() !== 'POST' ? route.continue() : route.fulfill({
    status: 400,
    contentType: 'text/html',
    body: '<div class="ui-alert ui-alert-wrong">Another alert</div><div id="stack-variables-content"><div class="ui-alert ui-alert-wrong">Why it was refused</div></div>',
  }));
  const added = page.locator('#variables .variables-add');
  await added.locator('[name="name"]').fill('GREETING');
  await added.locator('[name="value"]').fill('x');
  await added.locator('[name="value"]').press('Enter');
  await expect(page.locator('[data-not-saved]')).toHaveText('Why it was refused');
});
