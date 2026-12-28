const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

test('a module in a folder is edited, and Validate and Format say why they are off', async ({ page }) => {
  await page.goto(new URL(`${stackPath('observability')}/edit`, process.env.BRINE_FIXTURE_BASE_URL).href);
  const file = 'modules/settings & local.pkl';
  const moduleLink = page.getByRole('link', { name: file });
  await moduleLink.focus();
  await page.keyboard.press('Enter');
  await expect(moduleLink).toHaveAttribute('aria-current', 'page');
  const label = `Pkl file contents: ${file}`;
  const editor = page.locator('.cm-content');
  await expect(editor).toHaveText('value = 1');
  await editor.focus();
  await expect(editor).toBeFocused();
  await expect(editor).toHaveAttribute('role', 'textbox');
  await expect(editor).toHaveAccessibleName(label);
  await expect(page.getByRole('button', { name: 'Delete file' })).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Set as entrypoint' })).toHaveCount(0);
  const sent = [];
  page.on('request', request => { if (request.method() === 'POST') sent.push(request.url()); });
  for (const [name, why] of [['Validate', 'Save this file, then validate that one.'], ['Format', 'Files in folders cannot be formatted here.']]) {
    const button = page.getByRole('button', { name, exact: true });
    await expect(button).toHaveAttribute('aria-disabled', 'true');
    await button.focus();
    await page.keyboard.press('Enter');
    await expect(page.locator('#toasts')).toContainText(why);
  }
  expect(sent).toEqual([]);
});
