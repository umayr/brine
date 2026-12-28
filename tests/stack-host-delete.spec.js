const { test, expect } = require('@playwright/test');
const fs = require('node:fs');
const path = require('node:path');
const { apiStackPath, stackPath } = require('./helpers/stack.cjs');

// Deleting a stack that deploys to a paired host (cmd/brine-fixture-hosts
// --containers, stack "media" on alpha). The fixture mounts no API, so the
// DELETE is answered here.
const base = process.env.BRINE_HOSTS_CONTAINERS_BASE_URL;
const password = process.env.BRINE_VISUAL_PASSWORD;
test.skip(!base || !password, 'Hosts containers fixture required');

const shots = process.env.BRINE_SHOTS_DIR;
const remains = '1 of this stack\'s containers remain on alpha. Nothing was deleted.';
let state;
test.beforeAll(async ({ browser }) => {
  const context = await browser.newContext();
  const page = await context.newPage();
  await page.goto(new URL('/login', base).href);
  await page.getByLabel('Username').fill('admin');
  await page.getByLabel('Password').fill(password);
  await page.getByRole('button', { name: /sign in|log in/i }).click();
  await expect(page).toHaveURL(new URL('/', base).href);
  state = await context.storageState();
  await context.close();
});

async function open(browser, url, theme, width) {
  const context = await browser.newContext({ storageState: state, viewport: { width, height: 900 } });
  await context.addInitScript(t => localStorage.setItem('theme', t), theme);
  const page = await context.newPage();
  const sent = [];
  await page.route(`**${apiStackPath('media', 'alpha')}`, route => {
    sent.push(route.request().postDataJSON());
    return route.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: remains, code: 'not_deleted' }) });
  });
  await page.goto(new URL(url, base).href);
  await expect(page.locator('html')).toHaveAttribute('data-theme', theme);
  return { page, context, sent };
}

const noOverflow = async page => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
async function snap(page, name) { if (shots) { fs.mkdirSync(shots, { recursive: true }); await page.screenshot({ path: path.join(shots, name + '.png') }); } }

for (const theme of ['dark', 'light']) {
  for (const width of [390, 1440]) {
    test(`host stack page Delete, ${theme} ${width}px`, async ({ browser }) => {
      const { page, context, sent } = await open(browser, stackPath('media', 'alpha'), theme, width);
      const remove = page.locator('#stack-delete-button');
      if (width <= 680) await page.getByRole('group', { name: 'Stack actions' }).getByRole('button', { name: 'More' }).click();
      await remove.scrollIntoViewIfNeeded();
      await expect(remove).toBeInViewport();
      await noOverflow(page);
      await remove.click();
      const ask = page.locator('#confirm-modal');
      await expect(ask).toContainText('Nothing on the host is changed');
      await expect(ask).toBeInViewport({ ratio: 1 });
      await ask.getByRole('textbox').fill('media');
      await ask.getByRole('button', { name: 'Delete' }).click();
      await expect(page.locator('#stack-delete-result')).toHaveText(remains);
      expect(sent).toEqual([{ remove_containers: false, confirm: 'media' }]);
      await noOverflow(page);
      await snap(page, `detail-${theme}-${width}`);
      await context.close();
    });

    test(`the host stack list offers no Delete; the row leads to it, ${theme} ${width}px`, async ({ browser }) => {
      const { page, context, sent } = await open(browser, '/stacks', theme, width);
      const link = page.locator('#stack-open-media');
      await expect(link).toBeVisible();
      await expect(page.locator('#stack-inventory').getByRole('button', { name: /delete/i })).toHaveCount(0);
      await noOverflow(page);
      await snap(page, `list-${theme}-${width}`);
      await link.click();
      await expect(page).toHaveURL(new URL(stackPath('media', 'alpha'), base).href);
      await expect(page.locator('#stack-delete-button')).toBeAttached();
      expect(sent).toEqual([]);
      await context.close();
    });
  }
}
