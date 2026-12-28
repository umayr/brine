const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

// A stack's move over synthetic hosts, by keyboard alone. "notes" moves from
// attic to barn, the first copy of "wiki" from cabin to dock arrives changed, and
// "ledger" on dock cannot move to cabin.
const base = process.env.BRINE_MOVES_BASE_URL;

let cookies;
async function open(page, path) {
  if (cookies) {
    await page.context().addCookies(cookies);
    await page.goto(base + path);
    return;
  }
  await page.goto(`${base}/login?next=${encodeURIComponent(path)}`);
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL('**' + path);
  cookies = await page.context().cookies();
}

// looks takes the page as it is in both themes and widths, and fails if it is
// wider than the screen.
async function looks(page, info, name) {
  for (const width of [1440, 390]) {
    await page.setViewportSize({ width, height: 900 });
    for (const theme of ['dark', 'light']) {
      await page.evaluate(value => localStorage.setItem('theme', value), theme);
      await page.reload();
      expect(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth), `${name} ${theme} ${width}`).toBeLessThanOrEqual(0);
      await page.screenshot({ path: info.outputPath(`${name}-${theme}-${width}.png`), fullPage: true });
    }
  }
  await page.setViewportSize({ width: 1440, height: 900 });
}

async function press(locator) {
  await locator.focus();
  await locator.press('Enter');
}

async function review(page, host) {
  await page.getByLabel('Move to').focus();
  await page.keyboard.type(host);
  await press(page.locator('#move-review'));
}

test('a stack moves with its data, and returns', async ({ page }, info) => {
  test.setTimeout(120000);
  await open(page, stackPath('notes', 'attic'));
  await press(page.getByRole('tab', { name: 'Overview' }));
  await press(page.locator('h1 .ui-opens'));
  await press(page.getByRole('button', { name: 'Change target' }));
  await expect(page.locator('#stack-move-link')).toBeVisible();
  await press(page.locator('#stack-move-link'));
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Move notes to another host');
  await review(page, 'barn');
  await expect(page.locator('#move-reviewing')).toContainText('notes_db');
  await expect(page.locator('#move-reviewed')).toContainText('To barn');
  await expect(page.getByRole('table', { name: 'What will be copied' })).toContainText('87.9 KB');
  await expect(page.locator('#move-warnings')).toContainText('2 snapshots');
  await looks(page, info, 'review');

  const name = page.getByLabel('Type notes to continue');
  await name.fill('note');
  await name.press('Enter');
  await expect(page.getByRole('alert')).toContainText('name');
  await expect(page.locator('.move-now')).toHaveCount(0);
  await name.fill('notes');
  await name.press('Enter');
  await expect(page.locator('.move-step[aria-current=step]')).toContainText('Copy');
  await expect(page.locator('#move-progress')).toContainText('of');
  await page.screenshot({ path: info.outputPath('copying.png'), fullPage: true });
  await page.goto(`${base}/stacks`);
  await expect(page.locator('main')).toContainText('moving to barn');
  await page.goto(`${base}${stackPath('notes', 'attic')}`);
  await expect(page.locator('main')).toContainText('Moving to barn');
  await press(page.locator('#stack-move a'));

  // The panel follows the move without a reload.
  await expect(page.locator('.move-status')).toContainText('Moved', { timeout: 30000 });
  await expect(page.locator('#move-plan')).toHaveText('Open the stack to plan on barn');
  await expect(page.locator('.move-command')).toHaveText('docker volume rm notes_db');
  await looks(page, info, 'moved');

  await press(page.locator('summary', { hasText: 'Return to the old copy' }));
  await expect(page.locator('details[open]')).toContainText('Everything written on barn');
  await page.getByLabel('Type notes to continue').first().fill('notes');
  await page.getByLabel('Type notes to continue').first().press('Enter');
  await expect(page.locator('.move-status')).toContainText('Back on the old copy', { timeout: 30000 });
  await expect(page.locator('#move-plan')).toHaveText('Open the stack to plan on attic');
});

test('a copy that differs waits for a person, who cancels', async ({ page }, info) => {
  test.setTimeout(120000);
  await open(page, `${stackPath('wiki', 'cabin')}/move`);
  await review(page, 'dock');
  await page.getByLabel('Type wiki to continue').fill('wiki');
  await page.getByLabel('Type wiki to continue').press('Enter');
  await expect(page.locator('.move-status')).toContainText('Waits for you', { timeout: 30000 });
  await expect(page.locator('#move-why')).toContainText('dock');
  await expect(page.locator('#move-app')).toContainText('neither host starts it');
  await expect(page.getByRole('row', { name: 'wiki_db' })).toContainText('not copied yet');
  await looks(page, info, 'waits');
  await page.goto(`${base}/attention`);
  await expect(page.getByText('Move waits for you')).toBeVisible();

  await page.goto(`${base}${stackPath('wiki', 'cabin')}/move`);
  await press(page.locator('#move-cancel'));
  const dialog = page.getByRole('dialog');
  await expect(dialog).toContainText('stays on cabin');
  await press(dialog.getByRole('button', { name: 'Cancel the move' }));
  await expect(page.locator('.move-status')).toContainText('Cancelled', { timeout: 30000 });
  await expect(page.locator('#move-plan')).toHaveText('Open the stack to plan on cabin');
});

test('everything that stands against a move is said at once', async ({ page }, info) => {
  await open(page, `${stackPath('ledger', 'dock')}/move`);
  await review(page, 'cabin');
  const against = page.locator('#move-against');
  await expect(against).toContainText('shared_books');
  await expect(against).toContainText('port 8080');
  await expect(page.locator('#move-start')).toHaveCount(0);
  await looks(page, info, 'refused');
});
