const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

// Deploys that a running job holds up. The fixture's jobs and engine answer from memory; nothing runs. The tests run
// in order: they act on the same stacks.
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

const dialog = page => page.locator('#job-dialog');
const send = page => page.locator('[data-host-apply-button]');
const line = page => page.locator('#stack-waits [data-waits-says]');
const cancelWait = page => page.locator('#stack-waits-cancel');
const jobRunning = (page, stack, running) => page.request.get(`${root}/fixture/held?stack=${stack}&running=${running}`);

async function open(page, stack) {
  await page.goto(root + stackPath(stack));
}
// review plans an action and waits for its send button.
async function review(page, stack, button = '#host-plan-button') {
  await open(page, stack);
  await page.locator(button).click();
  await expect(send(page)).toBeEnabled();
}
async function meet(page) {
  await send(page).click();
  await expect(dialog(page)).toBeVisible();
}

test('the dialog keeps the review, and Cancel and Escape return to the send button', async ({ page }) => {
  await review(page, 'pantry', '#host-teardown-button');
  const typed = page.locator('[data-host-apply] [name="confirm"]');
  await typed.fill('pantry');
  await meet(page);
  await expect(page.locator('#job-dialog-title')).toHaveText('sync is running');
  await expect(page.locator('#job-dialog-text')).toContainText('This removes what it uses.');
  await expect(page.locator('#job-dialog-restart')).toHaveText('Stop job');
  await expect(page.locator('#job-dialog-cancel')).toBeFocused();
  await page.locator('#job-dialog-cancel').click();
  await expect(dialog(page)).toHaveCount(0);
  await expect(send(page)).toBeFocused();
  await expect(typed).toHaveValue('pantry');

  await page.keyboard.press('Enter');
  await expect(dialog(page)).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(dialog(page)).toHaveCount(0);
  await expect(send(page)).toBeFocused();
  await expect(typed).toHaveValue('pantry');
});

test('a job that is only waited for offers no restart', async ({ page }) => {
  await review(page, 'cellar');
  await meet(page);
  await expect(page.locator('#job-dialog-title')).toHaveText('vacuum is running');
  await expect(page.locator('#job-dialog-wait')).toHaveText('Wait for it');
  await expect(page.locator('#job-dialog-restart')).toHaveCount(0);
});

test('a choice is sent once, with the buttons off meanwhile', async ({ page }) => {
  await review(page, 'cellar');
  await meet(page);
  let release;
  const gate = new Promise(resolve => { release = resolve; });
  let sends = 0;
  await page.route('**/host/apply', async route => { sends++; await gate; await route.abort(); });
  await page.locator('#job-dialog-wait').click();
  await expect(page.locator('#job-dialog-wait')).toBeDisabled();
  await expect(page.locator('#job-dialog-cancel')).toBeDisabled();
  await page.keyboard.press('Escape');
  await expect(dialog(page)).toBeVisible();
  release();
  await expect(dialog(page)).toHaveCount(0);
  await expect(page.locator('[data-host-not-sent]')).toBeVisible();
  expect(sends).toBe(1);
});

test('waiting is said on the page, and Cancel ends it', async ({ page }) => {
  await review(page, 'pantry');
  await meet(page);
  await page.locator('#job-dialog-wait').click();
  await expect(line(page)).toHaveText('Waits for job sync');
  await expect(dialog(page)).toHaveCount(0);
  await expect(page.locator('#tab-Overview')).toHaveAttribute('aria-selected', 'true');
  await expect(cancelWait(page)).toBeFocused();
  await page.locator('#stack-waits-line').press('Enter');
  await expect(page.locator('[data-waits-who]')).toContainText('the local owner, since');
  // It is there for a page opened later, and beside a new plan that is not sent.
  await page.reload();
  await expect(line(page)).toHaveText('Waits for job sync');
  await expect(page.locator('[data-host-ends-wait]')).toHaveCount(0);
  await page.locator('#host-plan-button').click();
  await expect(page.locator('[data-host-ends-wait]')).toHaveText('Replaces the deploy that the local owner has waiting');
  await page.locator('#tab-Overview').click();
  await expect(line(page)).toHaveText('Waits for job sync');
  await cancelWait(page).press('Enter');
  await expect(line(page)).toHaveCount(0);
  await expect(page.locator('[data-waits-ended]')).toHaveCount(0);
  await page.reload();
  await expect(page.locator('#stack-waits')).toBeAttached();
  await expect(line(page)).toHaveCount(0);
});

test('the line turns into the deploy once the run has ended', async ({ page }) => {
  test.setTimeout(60_000);
  await review(page, 'pantry');
  await meet(page);
  await page.locator('#job-dialog-wait').click();
  await expect(line(page)).toBeVisible();
  await jobRunning(page, 'pantry', false);
  await expect(page.locator('#stack-deploy [data-host-outcome]')).toContainText('Deployed', { timeout: 40_000 });
  await expect(line(page)).toHaveCount(0);
  await jobRunning(page, 'pantry', true);
});

test('Restart job sends the plan with the run it showed', async ({ page }) => {
  await review(page, 'pantry');
  await meet(page);
  await expect(page.locator('#job-dialog-restart')).toHaveText('Restart job');
  const sent = page.waitForRequest(request => request.url().endsWith('/host/apply'));
  await page.locator('#job-dialog-restart').click();
  expect(new URLSearchParams((await sent).postData()).getAll('stop_runs')).toEqual(['a1111111111111111111111111111111']);
  await expect(dialog(page)).toHaveCount(0);
  await expect(page.locator('#stack-deploy [data-host-outcome]')).toContainText('Deployed');
});

test('a waiting commit is skipped', async ({ page }) => {
  await open(page, 'garden');
  await expect(line(page)).toHaveText('Waits for job water');
  await expect(cancelWait(page)).toHaveText('Skip this commit');
  await page.locator('#stack-waits-line').click();
  await expect(page.locator('[data-waits-who]')).toContainText('Git commit 4f2a9c1, since');
  await cancelWait(page).click();
  await expect(line(page)).toHaveCount(0);
  await page.reload();
  await expect(page.locator('#stack-waits')).toBeAttached();
  await expect(line(page)).toHaveCount(0);
});
