const { test, expect } = require('@playwright/test');
const { asOwner, asPerson } = require('./people');
const root = process.env.BRINE_PROPOSE_BASE_URL;
const stack = '/stacks/local/homepage';

async function fitsEverywhere(page, name) {
  for (const theme of ['light', 'dark']) {
    for (const [width, height] of [[1440, 1000], [1200, 900], [390, 844]]) {
      await page.setViewportSize({ width, height });
      await page.evaluate(value => { localStorage.setItem('theme', value); document.documentElement.dataset.theme = value; }, theme);
      expect(await page.evaluate(() => document.documentElement.scrollWidth), `${name} ${theme} ${width}`).toBeLessThanOrEqual(width);
      await page.screenshot({ path: test.info().outputPath(`${name}-${theme}-${width}.png`), fullPage: true });
    }
  }
  await page.setViewportSize({ width: 1440, height: 1000 });
}

async function signedIn(browser, name) {
  const page = await asPerson(browser, root, name);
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

async function setLevel(admin, name, value) {
  await admin.goto(`${root}/settings/people/access?handle=sso%3A${name}`);
  const level = admin.locator('[data-access-lines] [data-line]').first().locator('[name="level"]');
  await level.selectOption(value);
  await admin.locator('#person-access button[type="submit"]').first().click();
  await expect(level).toHaveValue(value);
}

// Types a line at the start of the file that is shown.
async function writeFirst(page, line) {
  await page.locator('[data-propose-file]:visible .cm-content').click();
  await page.keyboard.press(process.platform === 'darwin' ? 'Meta+ArrowUp' : 'Control+Home');
  await page.keyboard.insertText(line);
  await page.keyboard.press('Enter');
}

// What a check says stands below the buttons and above the files, in view.
async function saidAboveTheFiles(page, button, files) {
  await page.setViewportSize({ width: 1200, height: 900 });
  await page.evaluate(() => window.scrollTo(0, 0));
  const said = page.locator('#compose-diagnostic');
  await expect(said).toBeInViewport();
  const [pressed, box, below] = await Promise.all([button, '#compose-diagnostic', files].map(s => page.locator(s).boundingBox()));
  expect(box.y).toBeGreaterThanOrEqual(pressed.y + pressed.height);
  expect(below.y).toBeGreaterThanOrEqual(box.y + box.height);
  await page.setViewportSize({ width: 1440, height: 1000 });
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
  const admin = await asOwner(browser, root);
  await give(admin, 'sam');
  // The page names all four levels.
  await admin.locator('[aria-controls="access-levels"]').click();
  await expect(admin.locator('#access-levels dt')).toHaveText(['View', 'Deploy', 'Propose', 'Edit']);
  await expect(admin.locator('[data-access-lines] [name="level"] option')).toHaveText(['View', 'Deploy', 'Propose', 'Edit']);
  await fitsEverywhere(admin, 'person');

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
  await saidAboveTheFiles(page, '#propose-validate', '#propose-form .nf-bar');
  await fitsEverywhere(page, 'errors');

  // It can be proposed all the same, and the page then says what is wrong.
  await page.locator('#propose-save').click();
  await expect(page.locator('[data-propose-word]')).toHaveText('Waiting');
  await expect(problem).toHaveAttribute('data-line', '6');
  await fitsEverywhere(page, 'broken');
  await page.locator('#propose-withdraw').click();
  await page.locator('#modal-confirm-btn').click();
  await expect(page.locator('#propose-state')).toHaveCount(0);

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
  await expect(admin.getByRole('main')).toContainText('Proposal to review');
  await admin.locator('a[href^="/drafts/"]').first().click();
  await expect(admin.getByRole('heading', { level: 1 })).toHaveText('Proposal for homepage');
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

  // Another's proposal is accepted while sam's waits. Where their changes do not
  // meet, sam's is put onto it and shows what is sam's alone.
  await writeFirst(page, '// second by sam');
  await page.locator('#propose-save').click();
  await expect(page.locator('[data-propose-word]')).toHaveText('Waiting');
  await expect(page.locator('#propose-since')).toHaveCount(0);
  await give(admin, 'eli');
  const eli = await signedIn(browser, 'eli');
  const byEli = async line => {
    await eli.reload();
    await eli.locator('[data-propose-file]:visible .cm-content').waitFor();
    await write(eli, line);
    await eli.locator('#propose-save').click();
    await expect(eli.locator('[data-propose-word]')).toHaveText('Waiting');
    await admin.goto(`${root}/attention`);
    await admin.locator('a[href^="/drafts/"]').first().click();
    await expect(admin.getByText(/Saved by eli/).first()).toBeVisible();
    await expect(accept).toBeEnabled();
    await accept.click();
    await admin.waitForURL(`${root}${stack}**`);
  };
  await byEli('// by eli');

  const text = page.locator('[data-propose-file]:visible .cm-content');
  await page.reload();
  await expect(page.locator('[data-propose-word]')).toHaveText('Outdated');
  await expect(page.locator('#propose-since .ui-diff-src-add')).toContainText('// second by sam');
  await expect(page.locator('#propose-since .ui-diff-src-remove')).toHaveCount(0);
  await expect(text).toContainText('// second by sam');
  await expect(text).toContainText('// by eli');
  await fitsEverywhere(page, 'outdated');
  await page.locator('#propose-since pre').focus();
  await expect(page.locator('#propose-since pre')).toBeFocused();
  await page.locator('#propose-save').press('Enter');
  await expect(page.locator('[data-propose-word]')).toHaveText('Waiting');
  await expect(page.locator('#propose-since')).toHaveCount(0);

  // Where they meet, Propose says what it removes, and asks.
  await text.waitFor();
  await write(page, '// third by sam');
  await page.locator('#propose-save').click();
  await expect(page.locator('#propose-since')).toHaveCount(0);
  await byEli('// second by eli');
  await page.reload();
  await expect(page.locator('#propose-since .ui-diff-src-remove')).toContainText('// second by eli');
  await text.waitFor();
  const asked = page.getByRole('dialog');
  // Validate removes nothing, and does not ask.
  await page.locator('#propose-validate').click();
  await expect(page.locator('#compose-diagnostic')).toContainText('No problems');
  await expect(asked).toBeHidden();
  await page.locator('#propose-save').click();
  await expect(asked).toContainText('Lines saved since are removed.');
  await fitsEverywhere(page, 'asks');
  await asked.getByRole('button', { name: 'Cancel' }).click();
  await expect(page.locator('[data-propose-word]')).toHaveText('Outdated');
  await page.locator('#propose-save').click();
  await asked.getByRole('button', { name: 'Propose' }).click();
  await expect(page.locator('[data-propose-word]')).toHaveText('Waiting');
  await expect(page.locator('#propose-since')).toHaveCount(0);

  // Their access is lowered while they type: the page stays, keeps the text and
  // says why.
  await eli.reload();
  await eli.locator('[data-propose-file]:visible .cm-content').waitFor();
  await write(eli, '// kept by eli');
  await setLevel(admin, 'eli', 'deploy');
  for (const button of ['#propose-validate', '#propose-save']) {
    await eli.locator(button).click();
    await expect(eli.locator('[data-signed-out]')).toContainText('Not proposed: you were signed out.');
    await expect(eli.locator('[data-propose-file]:visible .cm-content')).toContainText('// kept by eli');
    await expect(eli).toHaveURL(`${root}${stack}?tab=compose`);
    await expect(eli.locator('#toasts > *')).toHaveCount(1);
  }
  await fitsEverywhere(eli, 'signed-out');

  // Raised to Edit, sam saves the files and can only take the proposal back.
  await setLevel(admin, 'sam', 'edit');
  const raised = await signedIn(browser, 'sam');
  await expect(raised.locator('[data-propose-word]')).toHaveText('Waiting');
  await expect(raised.locator('#propose-form')).toHaveCount(0);
  await expect(raised.locator(`a[href="${stack}/edit"]`).first()).toBeVisible();
  await fitsEverywhere(raised, 'raised');
  await raised.locator('#propose-withdraw').press('Enter');
  await raised.getByRole('dialog').getByRole('button', { name: 'Take back' }).click();
  await expect(raised.locator('#stack-source')).toBeVisible();
  await expect(raised.locator('#propose-state')).toHaveCount(0);
});
