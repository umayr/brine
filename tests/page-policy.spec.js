const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

// What a page's policy stops, the browser only says in its console. This opens
// each kind of page and expects it to say nothing.
const base = process.env.BRINE_ROLLBACK_BASE_URL;
const pages = ['/', '/attention', '/activity', '/stacks', stackPath('library'), `${stackPath('library')}?tab=compose`, `${stackPath('library')}?tab=logs`,
  `${stackPath('library')}?tab=history`, `${stackPath('library')}/edit`, `${stackPath('library')}/variables`, '/stacks/new', '/containers', '/resources/images', '/resources/disk',
  '/resources/networks', '/resources/volumes', '/recipes', '/recipes/new', '/hosts', '/variables', '/settings', '/settings/general',
  '/settings/git', '/settings/registries', '/settings/updates', '/settings/backup', '/settings/webhooks', '/settings/agents', '/settings/live-updates'];

test('no page asks for what its policy stops', async ({ page }) => {
  test.setTimeout(120000);
  const stopped = [];
  page.on('console', message => {
    if (/Content Security Policy|evalDisallowed/i.test(message.text())) stopped.push(`${page.url()}: ${message.text()}`);
  });
  page.on('pageerror', error => stopped.push(`${page.url()}: ${error}`));
  await page.goto(`${base}/login`);
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL(`${base}/`);
  for (const path of pages) {
    const answer = await page.goto(base + path, { waitUntil: 'load' });
    const policy = await answer.headerValue('content-security-policy');
    if (!policy?.includes("script-src 'self' 'nonce-")) stopped.push(`${path}: answered ${answer.status()} with the policy ${policy}`);
    await page.waitForTimeout(300);
  }
  await page.goto(`${base}${stackPath('library')}/edit`);
  await page.locator('.cm-content').first().click();
  await page.keyboard.type('// typed');
  await expect(page.locator('.cm-content').first()).toContainText('// typed');
  expect(stopped).toEqual([]);

  // Text that is a script when read as HTML does not run.
  const ran = await page.evaluate(() => {
    const at = document.createElement('div');
    at.innerHTML = '<button onclick="window.ran = true"></button>';
    document.body.append(at);
    at.firstChild.click();
    return window.ran === true;
  });
  expect(ran).toBe(false);
});
