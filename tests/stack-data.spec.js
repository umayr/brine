const { test, expect } = require('@playwright/test');
const { readFileSync } = require('node:fs');
const { stackPath } = require('./helpers/stack.cjs');

// Settings → Files and a stack's Files tab, over the fixture's synthetic volume.
const root = process.env.BRINE_FILES_BASE_URL;
const password = 'fixture-only-not-a-secret';

// One sign-in and one page: what the first test switches on, the others use.
test.describe.configure({ mode: 'serial' });
let page;
test.beforeAll(async ({ browser }) => {
  page = await (await browser.newContext({ viewport: { width: 1440, height: 1000 } })).newPage();
  await page.goto(`${root}/login?next=%2Fstacks%2Flocal%2Fhomepage`);
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill(password);
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL(`**${stackPath('homepage')}`);
});
test.afterAll(() => page.context().close());

async function fitsEverywhere(name) {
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

const files = () => page.locator('#stack-data');
const here = () => page.getByRole('navigation', { name: 'Path' }).locator('[aria-current]');
const folder = name => files().locator('button.data-name', { hasText: name });
// Opening files to owners is asked first: the dialog says who can read them.
const agree = async page => {
  const ask = page.getByRole('dialog');
  await expect(ask).toContainText('Files can hold secrets');
  await ask.getByRole('button', { name: "Open stacks' files" }).click();
};
const row = name => files().getByRole('row', { name });

test('Files are off until an owner opens them for a host, with the password', async () => {
  await expect(page.getByRole('tab', { name: 'Variables' })).toBeVisible();
  await expect(page.getByRole('tab', { name: 'Files' })).toHaveCount(0);
  await page.goto(`${root}/settings/files`);
  const on = page.getByRole('checkbox', { name: "Open stacks' files" });
  await expect(on).not.toBeChecked();
  await expect(page.getByRole('spinbutton')).toHaveValue('1024');
  await on.focus();
  await page.keyboard.press('Space');
  await page.keyboard.press('Tab');
  await page.keyboard.press('Tab');
  const host = page.locator('input[name="host"]');
  await expect(host).toBeFocused();
  await expect(host).not.toBeChecked();
  await page.keyboard.press('Space');
  await page.keyboard.press('Enter');
  await agree(page);
  await expect(page.getByRole('main').getByRole('status')).toContainText('Nothing was changed');
  await expect(on).not.toBeChecked();

  await on.check();
  await host.check();
  await page.getByLabel(/password/i).fill(password);
  await page.keyboard.press('Enter');
  await agree(page);
  await expect(page.getByText('Saved.')).toBeVisible();
  await expect(host).toBeChecked();
  await fitsEverywhere('settings');
});

test('A folder is opened, shown and left by keyboard alone', async () => {
  await page.goto(`${root}${stackPath('homepage')}`);
  await page.getByRole('tab', { name: 'Variables' }).focus();
  await page.keyboard.press('ArrowRight');
  await expect(page.getByRole('tab', { name: 'Files' })).toBeFocused();
  await expect(files()).toContainText('web at /srv');
  await expect(files()).toContainText('cannot be opened: it is not a plain local volume');
  await expect(folder('media-on-nfs')).toHaveCount(0);
  // What loads by itself leaves the focus where it is.
  await expect(page.getByRole('tab', { name: 'Files' })).toBeFocused();
  await fitsEverywhere('places');

  await folder('homepage_data').focus();
  await page.keyboard.press('Enter');
  await expect(here()).toHaveText('homepage_data');
  await expect(here()).toBeFocused();
  await expect(row(/^current/)).toContainText('link to /etc/passwd');
  await expect(row(/^current/).getByRole('button')).toHaveCount(0);
  await expect(row(/^app.sock/).getByRole('button')).toHaveCount(0);
  await expect(row(/^disk.img/)).toContainText('over the limit of 1.0 GB');
  await expect(row(/^disk.img/).getByRole('button')).toHaveCount(0);
  await fitsEverywhere('folder');

  await folder('config').focus();
  await page.keyboard.press('Enter');
  await expect(here()).toHaveText('config');
  await row(/^settings.yaml/).getByRole('button', { name: 'View' }).focus();
  await page.keyboard.press('Enter');
  await expect(here()).toBeFocused();
  await expect(files().locator('pre')).toContainText('# <b>not markup</b>');
  await fitsEverywhere('text');
  await page.getByRole('navigation', { name: 'Path' }).getByRole('button', { name: 'homepage_data' }).press('Enter');
  await expect(here()).toHaveText('homepage_data');
  await row(/^logo.png/).getByRole('button', { name: 'View' }).click();
  await expect(files()).toContainText('This is a binary file');
  await page.getByRole('navigation', { name: 'Path' }).getByRole('button', { name: 'All' }).press('Enter');
  await expect(files().getByRole('heading', { name: 'All volumes and folders' })).toBeFocused();
  await folder('data/cache').click();
  await expect(files()).toContainText('This folder is empty');
  expect(page.url()).not.toContain('cache');
});

test('A long path breaks into its folders on a phone', async () => {
  await page.setViewportSize({ width: 390, height: 800 });
  await page.goto(`${root}${stackPath('homepage')}`);
  await page.locator('.stack-more-tabs > summary').click();
  await page.locator('[data-more-tab="Files"]').click();
  await folder('homepage_data').click();
  await folder('uploads').click();
  await expect(files()).toContainText(String.raw`"two\nlines.txt"`);
  for (const name of ['a-folder-with', 'another-folder', '2026', '12']) await folder(name).click();
  await row(/^a-file-with/).getByRole('button', { name: 'View' }).click();
  await expect(files().locator('pre')).toHaveText('deep\n');
  await expect(page.getByRole('navigation', { name: 'Path' }).getByRole('button')).toHaveCount(7);
  await fitsEverywhere('long-path');
});

test('A file and a folder are downloaded, and one that is cut short fails', async () => {
  await page.goto(`${root}${stackPath('homepage')}?tab=files`);
  await folder('homepage_data').click();
  const agree = async button => {
    await button.click();
    const dialog = page.getByRole('dialog', { name: 'Download' });
    await expect(dialog).toContainText('Files can hold secrets');
    await dialog.getByRole('button', { name: 'Download' }).click();
  };
  const downloaded = async button => (await Promise.all([page.waitForEvent('download'), agree(button)]))[0];
  const ofRow = name => row(name).getByRole('button', { name: 'Download' });
  const download = name => downloaded(ofRow(name));
  const logo = await download(/^logo.png/);
  expect(logo.suggestedFilename()).toBe('logo.png');
  expect(readFileSync(await logo.path()).toString('latin1')).toBe('\x89PNG\r\n\x1a\n\x00synthetic');
  expect((await download(/^config/)).suggestedFilename()).toBe('config.tar');
  expect(await (await download(/^live.log/)).failure()).not.toBeNull();

  const all = await downloaded(files().getByRole('button', { name: 'Download all as .tar' }));
  expect(all.suggestedFilename()).toBe('homepage_data.tar');
  expect(await all.failure()).toBeNull();

  await folder('uploads').click();
  await agree(ofRow(/two/));
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Nothing was downloaded');
  await expect(page.getByRole('alert')).toContainText('it changed while it was read');
  await fitsEverywhere('refused');
  await page.getByRole('link', { name: 'Back to Files' }).click();
  await expect(files()).toContainText('web at /srv');
});

test('Switching it off closes the tab that is open', async () => {
  const other = await page.context().newPage();
  await other.goto(`${root}/settings/files`);
  await other.getByRole('checkbox', { name: "Open stacks' files" }).uncheck();
  await other.getByRole('button', { name: 'Save' }).click();
  await expect(other.getByText('Saved.')).toBeVisible();
  await other.close();
  await folder('homepage_data').click();
  await expect(page.locator('#stack-data-failed')).toContainText('switched off');
  await page.reload();
  await expect(page.getByRole('tab', { name: 'Files' })).toHaveCount(0);
});
