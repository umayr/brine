const { test, expect } = require('@playwright/test');
const { apiStackPath, stackPath } = require('./helpers/stack.cjs');
// The "repo" stack is a real checkout with a changed file, a file the editor
// made and an untracked file it did not.
const base = process.env.BRINE_LOCAL_DEPLOY_BASE_URL;

test('Commit and push lists the files by name and sends the reviewed token', async ({ page }, testInfo) => {
  await page.setViewportSize({ width: 390, height: 844 });
  let sent;  await page.route(`**${apiStackPath('repo')}/git/push`, route => {
    if (route.request().method() === 'GET') return route.continue();
    sent = route.request().postDataJSON();
    return route.fulfill({ contentType: 'text/plain', body: '[brine:done] git push complete\n' });
  });
  await page.goto(new URL(stackPath('repo'), base).href);
  await expect(page.locator('[data-git-unpushed]')).toContainText('Not pushed: 2 files.');
  const review = page.waitForResponse(res => res.url().endsWith('/git/push') && res.request().method() === 'GET');
  await page.getByRole('button', { name: 'Commit and push', exact: true }).click();
  const { token } = await (await review).json();
  const dialog = page.getByRole('dialog', { name: 'Commit and push' });
  const files = dialog.locator('#push-files');
  await expect(files).toContainText('changed compose.pkl');
  await expect(files).toContainText('new     extra.pkl');
  await expect(files).not.toContainText('data.db');
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
  await page.screenshot({ path: testInfo.outputPath('commit-and-push-390.png') });
  await dialog.getByRole('textbox', { name: 'Commit message' }).fill('Synthetic commit');
  await dialog.getByRole('button', { name: 'Commit and push', exact: true }).click();
  await expect(page.locator('#action-status')).toHaveText('complete');
  expect(sent).toEqual({ token, message: 'Synthetic commit' });
});

test('a review that lists a secret, or cannot be read, leaves the push disabled', async ({ page }) => {
  let answer = { status: 200, json: { token: 'synthetic', files: [{ status: 'changed', path: '.env' }], secrets: ['.env'] } };
  await page.route(`**${apiStackPath('repo')}/git/push`, route => route.fulfill(answer));
  await page.goto(new URL(stackPath('repo'), base).href);
  const opener = page.getByRole('button', { name: 'Commit and push', exact: true });
  const dialog = page.getByRole('dialog', { name: 'Commit and push' });
  const confirm = dialog.getByRole('button', { name: 'Commit and push', exact: true });
  await opener.click();
  await expect(dialog.locator('#push-files')).toContainText('Refused .env: the name says it holds keys or passwords.');
  await expect(confirm).toBeDisabled();
  await dialog.getByRole('button', { name: 'Cancel' }).click();
  // Unpushed commits alone need no message.
  answer = { status: 200, json: { token: 'synthetic', files: [], commits: ['abc1234 Synthetic commit'] } };
  await opener.click();
  await expect(dialog.locator('#push-files')).toContainText('abc1234 Synthetic commit');
  await expect(dialog.getByRole('textbox', { name: 'Commit message' })).toBeHidden();
  await expect(dialog.getByRole('button', { name: 'Push', exact: true })).toBeEnabled();
  await dialog.getByRole('button', { name: 'Cancel' }).click();
  answer = { status: 500, body: 'not a trusted diagnostic' };
  await opener.click();
  await expect(dialog.locator('#push-files')).toHaveText('The changes could not be read. Nothing was changed.');
  await expect(confirm).toBeDisabled();
});
