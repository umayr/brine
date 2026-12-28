const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

// The versions of a stack's files: in History, compared, restored and cleared. The
// fixture's agent is synthetic; the files and their history are its own.
const base = process.env.BRINE_VERSIONS_BASE_URL;
const overflow = page => page.evaluate(() => document.documentElement.scrollWidth - innerWidth);

// One sign-in for the file: the fixture limits them.
let cookies;
async function open(page, path = `${stackPath('wiki')}?tab=history`) {
  if (cookies) {
    await page.context().addCookies(cookies);
    await page.goto(base + path);
    return;
  }
  await page.goto(`${base}/login?next=${encodeURIComponent(path)}`);
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL(`**${path}`);
  cookies = await page.context().cookies();
}

async function save(page, text) {
  await open(page, `${stackPath('wiki')}/edit`);
  await page.locator('.cm-content').focus();
  await page.keyboard.press('ControlOrMeta+End');
  await page.keyboard.type(text);
  const saved = page.waitForResponse(r => r.request().method() === 'PUT');
  await page.getByRole('button', { name: 'Save', exact: true }).click();
  expect((await saved).ok()).toBe(true);
  // The editor leaves for the stack's page by itself.
  await page.waitForURL(`**${stackPath('wiki')}`);
}

const version = (page, n) => page.locator(`[data-version="${n}"]`);

test.describe.configure({ mode: 'serial' });

test('saves and a deploy are one list, with the newest and the deployed marked', async ({ page }) => {
  await open(page);
  await expect(page.locator('[data-versions-note]')).toContainText('not a version yet');
  await expect(page.getByRole('button', { name: 'Clear history' })).toHaveCount(0);
  await save(page, '\n// first ');
  await open(page, stackPath('wiki'));
  await page.locator('#host-plan-button').click();
  await page.locator('[data-host-review] [data-host-apply-button]').click();
  await expect(page.locator('#stack-deploy [data-level="done"]')).toBeVisible();
  await save(page, '\n// second ');
  await open(page);
  await expect(version(page, 3).locator('[data-version-newest]')).toBeVisible();
  await expect(version(page, 3)).toContainText(/Saved\s+newest\s+admin/);
  await expect(version(page, 3)).toContainText('1 file changed');
  await expect(version(page, 2).locator('[data-version-deployed]')).toBeVisible();
  await expect(version(page, 1)).toContainText('As Brine first kept it');
  await expect(version(page, 3).getByRole('link', { name: 'Restore version 3' })).toHaveCount(0);
  await expect(page.locator('[data-versions-note]')).toHaveCount(0);
  const order = await page.locator('#stack-host-history section').evaluateAll(all => all.map(s => s.dataset.version || 'request'));
  expect(order).toEqual(['3', 'request', '2', '1']);
});

for (const theme of ['dark', 'light']) {
  for (const width of [390, 1440]) {
    test(`${theme}, ${width}px: versions, their changes and the review, by keyboard`, async ({ page }) => {
      const shot = name => page.screenshot({ path: `.shots/versions-${name}-${theme}-${width}.png`, fullPage: true });
      await page.setViewportSize({ width, height: 900 });
      await page.addInitScript(value => localStorage.setItem('theme', value), theme);
      await open(page, stackPath('wiki'));
      // Restore among the stack's actions leads to the versions.
      const more = page.locator('#stack-restore-button');
      if (!await more.isVisible()) await page.getByRole('button', { name: /^(More|Actions|All actions)/ }).first().click();
      await more.focus();
      await page.keyboard.press('Enter');
      await expect(version(page, 3)).toBeVisible();
      await expect(page.locator('#panel-History')).toBeVisible();
      await shot('list');

      const changes = version(page, 3).getByRole('button', { name: /^Version 3/ });
      await changes.focus();
      await page.keyboard.press('Enter');
      const body = page.locator('#version-3-changes');
      await expect(body).toContainText('From version 2 to this one');
      await expect(body).toContainText('// second');
      await version(page, 1).getByRole('button', { name: /^Version 1/ }).press('Enter');
      await page.locator('#version-1-now').press('Enter');
      await expect(page.locator('#version-1-changes')).toContainText('to the files as they are now');
      await expect(page.locator('#version-1-now')).toHaveAttribute('aria-pressed', 'true');
      await expect(page.locator('#version-1-now')).toBeFocused();
      await expect(page.locator('#version-1-changes')).toContainText('// first');
      expect(await overflow(page)).toBeLessThanOrEqual(0);
      await shot('changes');

      // The exact time shows on focus.
      const time = version(page, 3).locator('.relative-time');
      await time.locator('[tabindex="0"], time').first().focus();
      await expect(time.locator('.exact-time')).toBeVisible();

      const restore = version(page, 1).getByRole('link', { name: 'Restore version 1' });
      await restore.focus();
      await page.keyboard.press('Enter');
      await expect(page.getByRole('heading', { level: 1 })).toHaveText('Restore version 1 of wiki');
      await expect(page.locator('main')).toContainText('// second');
      await expect(page.locator('main')).toContainText('Nothing is deployed');
      expect(await overflow(page)).toBeLessThanOrEqual(0);
      await shot('review');
      await page.getByRole('link', { name: 'Cancel' }).press('Enter');
      await expect(version(page, 3)).toBeVisible();
    });
  }
}

test('a restore is refused when the files changed since its review', async ({ page }) => {
  await open(page, `${stackPath('wiki')}/restore?version=1`);
  const other = await page.context().newPage();
  await save(other, '\n// third ');
  await other.close();
  await page.getByRole('button', { name: 'Restore', exact: true }).click();
  await expect(page.locator('#restore-note')).toContainText('Nothing was restored');
  await expect(page.locator('main')).toContainText('// third');
});

for (const width of [1440, 390]) {
  test(`${width}px: a restore is a new version, deploys nothing and offers Plan`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    const [from, made] = width === 1440 ? [1, 5] : [2, 6];
    await open(page, `${stackPath('wiki')}/restore?version=${from}`);
    await page.getByRole('button', { name: 'Restore', exact: true }).press('Enter');
    await page.waitForURL(`**${stackPath('wiki')}?tab=history`);
    await expect(version(page, made)).toContainText(`Version ${from} restored`);
    await expect(version(page, made).locator('[data-version-newest]')).toBeVisible();
    await expect(page.locator('#stack-host-history [data-host-record]')).toHaveCount(1);
    await page.getByRole('tab', { name: 'Overview', exact: true }).click();
    const held = page.locator('#stack-restored-source');
    await expect(held).toBeVisible();
    expect(await overflow(page)).toBeLessThanOrEqual(0);
    await page.screenshot({ path: `.shots/versions-restored-${width}.png`, fullPage: true });
    await held.getByRole('button', { name: 'Plan', exact: true }).press('Enter');
    await expect(page.locator('[data-host-review]')).toBeVisible();
  });
}

test('clearing says what stays and leaves one version', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 900 });
  await open(page);
  await page.getByRole('button', { name: 'Clear history' }).click();
  const dialog = page.getByRole('dialog').or(page.getByRole('alertdialog')).filter({ visible: true });
  await expect(dialog).toContainText('Backups of Brine made before now still have the old versions');
  await page.screenshot({ path: '.shots/versions-clear-390.png' });
  await dialog.getByRole('button', { name: 'Clear history' }).click();
  await expect(page.locator('#versions-result')).toContainText('History cleared');
  await expect(page.locator('[data-version]')).toHaveCount(1);
  await expect(page.locator('#stack-host-history [data-host-record]')).toHaveCount(1);
  await expect(page.getByRole('button', { name: 'Clear history' })).toHaveCount(0);
});

test('deleting says that the history goes too', async ({ page }) => {
  await open(page, stackPath('wiki'));
  await page.locator('#stack-delete-button').click();
  await expect(page.getByRole('dialog').or(page.getByRole('alertdialog')).filter({ visible: true })).toContainText('The history of its files is deleted too.');
});

test('a stack from Git has no versions here', async ({ page }) => {
  await open(page, `${stackPath('media')}?tab=history`);
  await expect(page.locator('#stack-host-history')).toContainText('Nothing deployed yet');
  await expect(page.locator('#stack-host-history')).not.toContainText('Versions');
  await expect(page.locator('#stack-restore-button')).toHaveCount(0);
});
