const { test, expect } = require('@playwright/test');
const root = process.env.BRINE_PROPOSE_BASE_URL;
const stack = '/stacks/local/homepage';

async function fitsEverywhere(page, name) {
  for (const theme of ['light', 'dark']) {
    for (const width of [1440, 390]) {
      await page.setViewportSize({ width, height: 1000 });
      await page.evaluate(value => { localStorage.setItem('theme', value); document.documentElement.dataset.theme = value; }, theme);
      expect(await page.evaluate(() => document.documentElement.scrollWidth), `${name} ${theme} ${width}`).toBeLessThanOrEqual(width);
      await page.screenshot({ path: test.info().outputPath(`${name}-${theme}-${width}.png`), fullPage: true });
    }
  }
  await page.setViewportSize({ width: 1440, height: 1000 });
}

async function owner(browser) {
  const page = await (await browser.newContext()).newPage();
  await page.goto(`${root}/login?next=/stacks`);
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
async function signedIn(browser, name) {
  const context = await browser.newContext();
  await context.addCookies([{ name: 'fixture-person', value: name, url: root }]);
  const page = await context.newPage();
  await page.goto(`${root}/login/oidc?next=${encodeURIComponent(stack)}`);
  await page.waitForURL(`${root}${stack}**`);
  await page.goto(`${root}${stack}?tab=compose`);
  return page;
}

async function give(admin, name) {
  await admin.goto(`${root}/settings/people/access?handle=sso%3A${name}`);
  await admin.locator('[data-access-add]').click();
  const line = admin.locator('[data-access-lines] [data-line]').first();
  await line.locator('[name="target"]').selectOption('stack:local/homepage');
  await line.locator('[name="level"]').selectOption('propose');
  await admin.locator('#person-access button[type="submit"]').first().click();
  await expect(line.locator('[name="level"]')).toHaveValue('propose');
}

// Types a line at the end of the file that is shown.
async function write(page, line) {
  const content = page.locator('[data-propose-file]:visible .cm-content');
  await content.click();
  await page.keyboard.press(process.platform === 'darwin' ? 'Meta+ArrowDown' : 'Control+End');
  await page.keyboard.press('Enter');
  await page.keyboard.insertText(line);
}

test('A person proposes a change and an owner accepts it', async ({ browser }) => {
  test.setTimeout(120_000);
  const admin = await owner(browser);
  await give(admin, 'sam');

  const page = await signedIn(browser, 'sam');
  await expect(page.locator('#propose-form')).toBeVisible();
  await expect(page.locator('[data-propose-file]:visible .cm-content')).toBeVisible();
  await expect(page.locator('#propose-state')).toHaveCount(0);

  // The errors show, with file and line, before anything is proposed.
  await write(page, '// not valid');
  await page.locator('#propose-validate').press('Enter');
  const problem = page.locator('#compose-diagnostic [data-problem]').first();
  await expect(problem).toHaveAttribute('data-file', 'compose.pkl');
  await expect(problem).toHaveAttribute('data-line', '6');
  await fitsEverywhere(page, 'errors');

  await page.reload();
  await page.locator('[data-propose-file]:visible .cm-content').waitFor();
  await write(page, '// proposed by sam');
  await fitsEverywhere(page, 'editor');
  await page.locator('#propose-form [name="note"]').fill('Says who asked for it');
  await page.locator('#propose-save').press('Enter');
  await expect(page.locator('[data-propose-word]')).toHaveText('Waiting');
  await expect(page.locator('[data-propose-file]:visible .cm-content')).toContainText('// proposed by sam');
  await fitsEverywhere(page, 'waiting');

  // Taking it back asks first; proposing again is as before.
  await page.locator('#propose-withdraw').click();
  await page.locator('#modal-confirm-btn').click();
  await expect(page.locator('#propose-save')).toBeVisible();
  await expect(page.locator('#propose-state')).toHaveCount(0);
  await page.locator('[data-propose-file]:visible .cm-content').waitFor();
  await write(page, '// proposed by sam');
  await page.locator('#propose-form [name="note"]').fill('Says who asked for it');
  await page.locator('#propose-save').click();
  await expect(page.locator('[data-propose-word]')).toHaveText('Waiting');

  await admin.goto(`${root}/attention`);
  await admin.locator('a[href^="/drafts/"]').first().click();
  await expect(admin.getByText('Says who asked for it')).toBeVisible();
  await expect(admin.getByText(/Saved by sam/)).toBeVisible();
  const accept = admin.locator('button[form="draft-accept"]');
  await expect(accept).toBeEnabled();
  await fitsEverywhere(admin, 'review');
  await accept.click();
  await admin.waitForURL(`${root}${stack}**`);
  await expect(admin.locator('#stack-proposed-source')).toBeVisible();
  await fitsEverywhere(admin, 'accepted');

  await admin.goto(`${root}${stack}?tab=history`);
  await expect(admin.locator('#panel-History')).toContainText('A proposal, accepted');
  await expect(admin.locator('#panel-History')).toContainText('sam, accepted by admin');
  await fitsEverywhere(admin, 'history');

  await page.goto(`${root}${stack}?tab=compose`);
  await expect(page.locator('#propose-state')).toHaveCount(0);
  await expect(page.locator('[data-propose-file]:visible .cm-content')).toContainText('// proposed by sam');

  // Another's proposal is accepted while sam's waits: sam is shown what theirs
  // now changes, and only then can propose it again.
  await write(page, '// second by sam');
  await page.locator('#propose-save').click();
  await expect(page.locator('[data-propose-word]')).toHaveText('Waiting');
  await expect(page.locator('#propose-since')).toHaveCount(0);
  await give(admin, 'eli');
  const eli = await signedIn(browser, 'eli');
  await write(eli, '// by eli');
  await eli.locator('#propose-save').click();
  await expect(eli.locator('[data-propose-word]')).toHaveText('Waiting');
  await admin.goto(`${root}/attention`);
  await admin.locator('a[href^="/drafts/"]').first().click();
  await expect(admin.getByText(/Saved by eli/).first()).toBeVisible();
  await expect(accept).toBeEnabled();
  await accept.click();
  await admin.waitForURL(`${root}${stack}**`);

  await page.reload();
  await expect(page.locator('[data-propose-word]')).toHaveText('Outdated');
  await expect(page.locator('#propose-since .ui-diff-src-remove')).toContainText('// by eli');
  await fitsEverywhere(page, 'outdated');
  await page.locator('#propose-since pre').focus();
  await expect(page.locator('#propose-since pre')).toBeFocused();
  await page.locator('#propose-save').press('Enter');
  await expect(page.locator('[data-propose-word]')).toHaveText('Waiting');
  await expect(page.locator('#propose-since')).toHaveCount(0);
});
