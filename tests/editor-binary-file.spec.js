const { test, expect } = require('@playwright/test');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { stackPath, webStackPath } = require('./helpers/stack.cjs');

// The fixture keeps certs/server.p12 in "observability": every byte value, so nothing
// about it is text. The page shows its size, never its bytes, downloads the
// same bytes, and fits a phone. The fixture is read-only, so uploads and
// deletes are answered by the test.
const file = 'certs/server.p12';
const edit = `${stackPath('observability')}/edit?file=` + encodeURIComponent(file);

test('a binary file is described and downloaded, not edited', async ({ page }) => {
  await page.goto(new URL(edit, process.env.BRINE_FIXTURE_BASE_URL).href);
  await expect(page.getByText('256 bytes, not text')).toBeVisible();
  await expect(page.locator('.cm-content')).toHaveCount(0);
  await expect(page.locator('#editor-form')).toHaveCount(0);
  await expect(page.getByRole('link', { name: file })).toHaveAttribute('aria-current', 'page');
  const [download] = await Promise.all([page.waitForEvent('download'), page.getByRole('link', { name: 'Download' }).click()]);
  expect(download.suggestedFilename()).toBe('server.p12');
  const got = fs.readFileSync(await download.path());
  expect(got.equals(Buffer.from(Array.from({ length: 256 }, (_, i) => i)))).toBe(true);
});

test('upload and replace send the file and follow the redirect; delete asks first and names the file', async ({ page }) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'brine-binary-'));
  const source = path.join(dir, 'new.bin');
  fs.writeFileSync(source, Buffer.from([0, 1, 2, 3]));
  const seen = [];
  await page.route(`**${webStackPath('observability')}/files/upload`, route => {
    seen.push(route.request().headers()['content-type']);
    // Only the first answers with the redirect; the page stays for the rest.
    if (seen.length === 1) return route.fulfill({ status: 200, headers: { 'HX-Redirect': `${stackPath('observability')}/edit?file=certs%2Fserver.p12&done=1` }, body: '' });
    return route.fulfill({ status: 200, contentType: 'text/html', body: '<div>Unable to upload</div>' });
  });
  await page.goto(new URL(edit, process.env.BRINE_FIXTURE_BASE_URL).href);
  await page.locator('#replace-file-form input[type=file]').setInputFiles(source);
  await page.getByRole('button', { name: 'Replace', exact: true }).click();
  await expect.poll(() => seen.length).toBe(1);
  expect(seen[0]).toContain('multipart/form-data');
  await expect(page).toHaveURL(/done=1/);
  await page.waitForLoadState('load');

  await page.getByTitle('Add file').click();
  const dialog = page.locator('#new-file-modal');
  await dialog.getByRole('button', { name: 'Upload' }).click();
  await expect(dialog.locator('#new-file-form')).toBeHidden();
  await dialog.locator('#upload-file-input').setInputFiles(source);
  await dialog.locator('#upload-file-name').fill('certs/other.bin');
  await dialog.locator('#upload-file-form').getByRole('button', { name: 'Upload' }).click();
  await expect.poll(() => seen.length).toBe(2);
  await dialog.locator('#upload-file-name').fill('../x.bin');
  expect(await dialog.locator('#upload-file-name').evaluate(el => el.validity.patternMismatch)).toBe(true);

  // Delete is asked about first, then sent for the file's own path.
  let deleted = '';
  await page.route(`**${webStackPath('observability')}/files/certs*`, route => { deleted = route.request().method() + ' ' + new URL(route.request().url()).pathname; return route.fulfill({ status: 200, headers: { 'HX-Redirect': `${stackPath('observability')}/edit` }, body: '' }); });
  await page.goto(new URL(edit, process.env.BRINE_FIXTURE_BASE_URL).href);
  await page.getByRole('button', { name: 'Delete file' }).click();
  await expect(page.locator('#modal-message')).toHaveText('Delete certs/server.p12?');
  await page.locator('#confirm-modal').getByRole('button', { name: 'Delete file' }).click();
  await expect.poll(() => deleted).toBe(`DELETE ${webStackPath('observability')}/files/certs%2Fserver.p12`);
  fs.rmSync(dir, { recursive: true, force: true });
});

for (const width of [390, 1024]) {
  test(`the binary file page fits ${width}px with its actions in view`, async ({ page }) => {
    await page.setViewportSize({ width, height: 800 });
    await page.goto(new URL(edit, process.env.BRINE_FIXTURE_BASE_URL).href);
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
    for (const name of ['Download', 'Replace', 'Delete file']) await expect(page.getByRole(name === 'Download' ? 'link' : 'button', { name, exact: true })).toBeVisible();
  });
}
