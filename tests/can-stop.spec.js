const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

// A service that says not now. The fixture's game says so to whatever would stop it, from memory; nothing runs. The
// tests run in order: they act on the same stacks.
const root = process.env.BRINE_JOBS_BASE_URL;
test.skip(!root, 'Requires the disposable authenticated jobs fixture');
test.describe.configure({ mode: 'serial' });

let state;
test.beforeAll(async ({ browser }) => {
  if (!root) return;
  const context = await browser.newContext();
  const page = await context.newPage();
  await page.goto(root + '/login');
  await page.getByLabel('Username').fill('admin');
  await page.getByLabel('Password').fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: /sign in|log in/i }).click();
  await expect(page).toHaveURL(root + '/');
  state = await context.storageState();
  await context.close();
});
test.beforeEach(async ({ context }) => { if (state) await context.addCookies(state.cookies); });

const dialog = page => page.locator('#not-now-dialog');
const anyway = page => page.locator('#not-now-anyway');
const apps = page => page.locator('#not-now-apps [data-not-now-app]');
const send = page => page.locator('[data-host-apply-button]');
// The plan to review: the record of an earlier request has its plan on the page too.
const plan = page => page.locator('[data-host-review]');
const open = (page, stack) => page.goto(root + stackPath(stack));
const narrow = page => page.setViewportSize({ width: 390, height: 844 });
const fits = async page => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBe(0);

async function review(page) {
  await open(page, 'arcade');
  await page.locator('#host-plan-button').click();
  await expect(send(page)).toBeEnabled();
}
// said is each body a request was sent with.
function said(page, path) {
  const bodies = [];
  page.on('request', request => {
    if (request.method() !== 'GET' && new URL(request.url()).pathname === path) bodies.push(new URLSearchParams(request.postData() || ''));
  });
  return bodies;
}

test('the plan says who asks first, and the dialog says what was said, by keyboard at 390 px', async ({ page }) => {
  await narrow(page);
  await review(page);
  await expect(plan(page).locator('[data-plan-asks="game"]')).toContainText('game asks first: nobody-playing');

  await send(page).focus();
  await page.keyboard.press('Enter');
  await expect(dialog(page)).toBeVisible();
  await expect(page.locator('#not-now-title')).toHaveText('game says not now');
  await expect(apps(page)).toHaveCount(1);
  // What the app said is text, whatever it looks like.
  await expect(apps(page).locator('bdi')).toContainText('playing <b>ranked</b> on a-server');
  await expect(apps(page).locator('b')).toHaveCount(0);
  await expect(anyway(page)).toHaveText('Deploy anyway');
  await expect(page.locator('#not-now-cancel')).toBeFocused();
  await fits(page);
  expect(await dialog(page).evaluate(el => el.scrollWidth - el.clientWidth)).toBe(0);

  await page.keyboard.press('Escape');
  await expect(dialog(page)).toHaveCount(0);
});

test('anyway sends a new request that names the service shown', async ({ page }) => {
  const sent = said(page, '/web/stacks/local/arcade/host/apply');
  await review(page);
  await send(page).click();
  await expect(anyway(page)).toBeVisible();
  await page.keyboard.press('Tab');
  await expect(anyway(page)).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(dialog(page)).toHaveCount(0);
  await expect(page.locator('[data-host-record]')).toHaveAttribute('data-level', 'done');
  expect(sent).toHaveLength(2);
  expect(sent[0].get('stop_anyway')).toBeNull();
  expect(sent[1].get('stop_anyway')).toBe('game');

  await page.reload();
  await expect(page.locator('#stack-asks-first')).toHaveText('game');
});

test('a container\'s restart asks in the same dialog', async ({ page }) => {
  const sent = said(page, '/web/containers/e5555555555555555555555555555555/restart');
  await open(page, 'arcade');
  const restart = page.locator('[data-stack-container-action][hx-post$="/restart"]').first();
  await restart.click();
  await expect(anyway(page)).toHaveText('Restart anyway');
  await anyway(page).click();
  await expect(dialog(page)).toHaveCount(0);
  await expect.poll(() => sent.length).toBe(2);
  expect(sent[1].get('stop_anyway')).toBe('game');
});

test('what waits for a yes says what was said, and is cancelled by keyboard at 390 px', async ({ page }) => {
  await narrow(page);
  await open(page, 'lobby');
  const line = page.locator('#stack-waits [data-waits-says]');
  await expect(line).toContainText('Waits:');
  await expect(line.locator('bdi')).toContainText('playing <b>ranked</b>');
  await expect(line.locator('bdi b')).toHaveCount(0);
  await fits(page);
  await page.locator('#stack-waits-cancel').focus();
  await page.keyboard.press('Enter');
  await expect(line).toHaveCount(0);
});

test('a save asks once the host has answered', async ({ page }) => {
  const sent = said(page, '/web/stacks/local/arcade/backups/run');
  await page.goto(root + stackPath('arcade') + '?tab=backups');
  await page.locator('#backup-now').click();
  await expect(anyway(page)).toHaveText('Save anyway');
  await anyway(page).click();
  await expect(dialog(page)).toHaveCount(0);
  await expect.poll(() => sent.length).toBe(2);
  expect(sent[1].get('stop_anyway')).toBe('game');
});

test('a failed beforeStop changed nothing, and can be passed over at 390 px', async ({ page }) => {
  const set = query => page.request.get(root + '/fixture/held?stack=arcade&' + query);
  await set('running=false');
  await set('hook=fails');
  const sent = said(page, '/web/stacks/local/arcade/host/apply');
  await narrow(page);
  await review(page);
  await expect(plan(page).locator('[data-plan-hook="beforeStop"]')).toHaveText('before the stop: save-world');
  await expect(plan(page).locator('[data-plan-hook="afterStart"]')).toHaveText('after the start: open-doors');

  await send(page).focus();
  await page.keyboard.press('Enter');
  await expect(page.locator('[data-host-record][data-words="Deploy failed, nothing changed"]').first()).toBeVisible();
  await expect(page.locator('#not-now-title')).toHaveText('save-world failed');
  await expect(apps(page)).toBeHidden();
  await expect(anyway(page)).toHaveText('Deploy anyway');
  await fits(page);
  await anyway(page).focus();
  await page.keyboard.press('Enter');
  await expect(dialog(page)).toHaveCount(0);
  await expect.poll(() => sent.length).toBe(2);
  expect(sent[1].get('stop_anyway')).toBe('game');
  await set('hook=passes');
  await set('running=true');
});

test('delete asks before it goes ahead', async ({ page }) => {
  await open(page, 'arcade');
  await page.locator('#stack-delete-button').click();
  await page.locator('#modal-name').fill('arcade');
  await page.locator('#modal-confirm-btn').click();
  await expect(anyway(page)).toHaveText('Delete anyway');
  await expect(page.locator('#not-now-title')).toHaveText('game says not now');
  await anyway(page).click();
  await expect(page).toHaveURL(root + '/stacks');
});
