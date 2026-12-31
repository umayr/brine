const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

// A server of its own stack: no other spec reads this stack's files there.
const address = path => new URL(stackPath('observability') + path, process.env.BRINE_FILES_BASE_URL).href;

const files = {
  'colours.yml': '# rules\njobs:\n  - name: node\n    every: 15\n',
  'colours.lua': '-- ports\nlocal ports = {\n\t80,\n}\n',
  'colours.txt': '# not a comment\nlocal x = 1\n',
};

async function upload(page, name, text) {
  await page.goto(address('/edit'));
  await page.locator('[data-dialog-open="new-file-modal"]').click();
  await page.locator('[data-add="upload-file-form"]').click();
  await page.locator('#upload-file-input').setInputFiles({ name, mimeType: 'text/plain', buffer: Buffer.from(text) });
  await page.locator('#upload-file-form [type="submit"]').click();
  await expect(page.locator(`.nf-tab[href$="file=${name}"]`)).toBeVisible();
}

test('plain files are coloured by their names, and saved as they are', async ({ page }) => {
  const refused = [];
  page.on('console', message => { if (message.text().includes('Content Security Policy')) refused.push(message.text()); });
  await page.goto(new URL('/login', process.env.BRINE_FILES_BASE_URL).href);
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await expect(page).not.toHaveURL(/login/);
  for (const [name, text] of Object.entries(files)) await upload(page, name, text);

  await page.goto(address('?tab=compose'));
  for (const name of Object.keys(files)) {
    await page.locator(`.pk-tab[data-file="${name}"]`).click();
    const panel = page.locator(`.pk-panel[data-file="${name}"]`);
    await expect(panel.locator('.ui-code-line')).toHaveCount(files[name].split('\n').length - 1);
    if (name.endsWith('.txt')) await expect(panel.locator('[class^="tok-"]')).toHaveCount(0);
    else await expect(panel.locator('.tok-comment')).toHaveCount(1);
    // Without the line numbers, which CSS draws, each line is the file's.
    expect(await panel.locator('.ui-code-line').allTextContents()).toEqual(files[name].split('\n').slice(0, -1));
  }

  // The editor's colours are classes that CodeMirror names itself.
  const coloured = page.locator('.cm-line span[class^="ͼ"]');
  for (const name of Object.keys(files)) {
    await page.goto(address(`/edit?file=${name}`));
    await expect(page.locator('.cm-line').first()).toHaveText(files[name].split('\n')[0]);
    // The building blocks are Pkl.
    await expect(page.locator('[data-blocks-button], [data-blocks-menu]')).toHaveCount(0);
    if (name.endsWith('.txt')) await expect(coloured).toHaveCount(0);
    else await expect(coloured.first()).toBeVisible();
  }

  // The format's own comment key, and the file's tabs and last newline kept.
  await page.goto(address('/edit?file=colours.lua'));
  await page.locator('.cm-line').first().click();
  await page.keyboard.press('ControlOrMeta+/');
  await expect(page.locator('.cm-line').first()).toHaveText('ports');
  await page.keyboard.press('ControlOrMeta+/');
  await page.keyboard.press('End');
  await page.keyboard.type('!');
  await page.locator('#editor-save').click();
  // A save leads to the stack's page, where the file is as it was written.
  await expect(page).not.toHaveURL(/\/edit/);
  await page.goto(address('/edit?file=colours.lua'));
  expect(await page.locator('#pkl-editor').inputValue()).toBe(files['colours.lua'].replace('-- ports', '-- ports!'));
  expect(refused).toEqual([]);

  await page.goto(address('/edit'));
  await expect(page.locator('[data-blocks-button]')).toBeVisible();

  // New stack shows the button for its Pkl files only.
  await page.goto(new URL('/stacks/new', process.env.BRINE_FILES_BASE_URL).href);
  await page.locator('[aria-controls="new-pkl"]').click();
  const blocks = page.locator('#pkl-source [data-blocks-button]');
  await expect(blocks).toBeVisible();
  await page.locator('#nf-add-file').click();
  await page.locator('#nf-new-name').fill('nginx.conf');
  await page.locator('#nf-confirm-add').click();
  await expect(blocks).toBeHidden();
  await page.locator('#nf-tabs [data-idx="0"]').click();
  await expect(blocks).toBeVisible();
});
