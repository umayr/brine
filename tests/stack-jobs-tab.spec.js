const { test, expect } = require('@playwright/test');
const { stackPath, webStackPath } = require('./helpers/stack.cjs');

// The fixture answers the jobs from memory; nothing runs. The tests run in
// order: they act on the same jobs.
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

const tabPath = webStackPath('chores') + '/job-tab';
const read = page => page.waitForResponse(response => new URL(response.url()).pathname === tabPath && response.request().method() === 'GET');
const row = (page, job) => page.locator(`[data-job="${job}"]`);
const act = (page, job, slot) => page.locator(`#job-${job}-${slot}`);

async function open(page, stack = 'chores') {
  await page.goto(root + stackPath(stack) + '?tab=jobs');
}

test('the tab is there for a stack with jobs, or whose jobs are not known', async ({ page }) => {
  await open(page);
  await expect(page.locator('#tab-Jobs')).toHaveAttribute('aria-selected', 'true');
  expect(await page.locator('[role="tab"]:visible').evaluateAll(tabs => tabs.map(tab => tab.id)))
    .toEqual(expect.arrayContaining(['tab-Logs', 'tab-Jobs', 'tab-Variables']));
  expect(await page.locator('#tab-Jobs').evaluate(tab => [tab.previousElementSibling.id, tab.nextElementSibling.id])).toEqual(['tab-Logs', 'tab-Variables']);
  await expect(page.locator('[data-job]')).toHaveCount(6);

  await open(page, 'attic');
  await expect(page.locator('[data-jobs-unread]')).toContainText('Jobs not readable');
  await open(page, 'shed');
  await expect(page.locator('[data-jobs-unread]')).toContainText('Host does not answer');

  await page.goto(root + stackPath('observability') + '?tab=jobs');
  await expect(page.locator('#tab-Overview')).toHaveAttribute('aria-selected', 'true');
  await expect(page.locator('#tab-Jobs')).toHaveCount(0);
});

test('an open row and run stay open while the running job is read again', async ({ page }) => {
  await page.addInitScript(() => localStorage.setItem('brine-live-updates', JSON.stringify({ enabled: true, interval: 5 })));
  await open(page);
  const opener = page.locator('#job-media-sync-opens');
  // By keyboard alone.
  await opener.press('Enter');
  await expect(opener).toHaveAttribute('aria-expanded', 'true');
  const run = page.locator('#job-media-sync-run-sync4-opens');
  await run.press('Enter');
  const log = page.locator('#job-media-sync-run-sync4-live pre');
  await expect(log).toContainText('step 1');

  // By itself, at the interval of this browser.
  await read(page);
  await expect(opener).toHaveAttribute('aria-expanded', 'true');
  await expect(run).toHaveAttribute('aria-expanded', 'true');
  await expect(run).toBeFocused();
  await expect(log).toContainText('step 2');

  // Also when the run's line says another time.
  await page.route(url => url.pathname === tabPath, async route => {
    const response = await route.fetch();
    const body = await response.text();
    const at = body.indexOf('>', body.indexOf('id="job-media-sync-run-sync4-opens"')) + 1;
    await route.fulfill({ response, body: body.slice(0, at) + '<span>later</span>' + body.slice(at) });
  });
  await read(page);
  await expect(run).toContainText('later');
  await expect(run).toBeFocused();
  await page.unroute(url => url.pathname === tabPath);

  // And when asked.
  await Promise.all([read(page), page.locator('#stack-jobs-refresh').click()]);
  await expect(opener).toHaveAttribute('aria-expanded', 'true');
  await expect(log).toBeVisible();

  // Not while the tab is not shown.
  await page.locator('#tab-Logs').click();
  let reads = 0;
  page.on('request', request => { if (new URL(request.url()).pathname === tabPath) reads++; });
  await page.waitForTimeout(6500);
  expect(reads).toBe(0);
  await expect(page.locator('#stack-jobs-refresh')).toBeHidden();
});

test('a run opens to its log and facts', async ({ page }) => {
  await open(page);
  await page.locator('#job-check-links-opens').click();
  await page.locator('#job-check-links-run-audit2-opens').click();
  const failed = page.locator('[data-job-run="audit2"]');
  await expect(failed).toContainText('Exit code');
  await expect(failed).toContainText('2 of 2');
  await expect(failed.locator('[data-job-log-cut]')).toBeVisible();
  await expect(failed.locator('pre')).toContainText('212 entries');

  await page.locator('#job-media-sync-opens').click();
  await page.locator('#job-media-sync-run-sync2-opens').click();
  // A time of day is the browser's.
  await expect(page.locator('[data-job-run="sync2"] small')).toContainText(/by the deploy of \d\d:\d\d/);
  await expect(page.locator('[data-job-run="sync2"] dd')).toContainText(/\d\d:\d\d, after the deploy/);
  await page.locator('#job-media-sync-run-sync1-opens').click();
  await expect(page.locator('[data-job-run="sync1"]')).toContainText('Log unavailable');
});

// Before the tests that change the jobs, so that the pictures show them as they
// were made.
for (const theme of ['light', 'dark']) {
  for (const width of [1440, 390]) {
    test(`the tab fits: ${theme} ${width}`, async ({ page }, testInfo) => {
      await page.emulateMedia({ colorScheme: theme });
      await page.setViewportSize({ width, height: 900 });
      await open(page);
      await expect(page.locator('[data-job]')).toHaveCount(6);
      // The tabs are on one line.
      const tops = await page.locator('[role="tab"]:visible').evaluateAll(tabs => tabs.map(tab => tab.getBoundingClientRect().top));
      expect(new Set(tops).size).toBe(1);
      await page.locator('#job-media-sync-opens').click();
      await expect(act(page, 'media-sync', 'run')).toBeVisible();
      if (width === 390) {
        // The actions are under the row's line, not below its runs, and the
        // keyboard goes the way the eye does.
        const stop = act(page, 'media-sync', 'run');
        await expect(stop).toHaveText('Stop');
        const at = await stop.boundingBox();
        const first = await row(page, 'media-sync').locator('[data-job-run]').first().boundingBox();
        expect(at.y + at.height).toBeLessThanOrEqual(first.y);
        await page.locator('#job-media-sync-opens').focus();
        for (const next of [stop, act(page, 'media-sync', 'pause'), page.locator('#job-media-sync-run-sync4-opens')]) {
          await page.keyboard.press('Tab');
          await expect(next).toBeFocused();
        }
        await page.evaluate(() => document.activeElement.blur());
      }
      await page.locator('#job-check-links-opens').click();
      await page.locator('#job-check-links-run-audit2-opens').click();
      await expect(page.locator('[data-job-run="audit2"] pre')).toBeVisible();
      await page.locator('#job-check-links-opens').click();
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
      await page.screenshot({ path: testInfo.outputPath(`jobs-${theme}-${width}.png`), fullPage: true, animations: 'disabled' });
      await page.locator('#job-check-links-opens').click();
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
      await page.screenshot({ path: testInfo.outputPath(`jobs-run-${theme}-${width}.png`), fullPage: true, animations: 'disabled' });
    });
  }
}

test('a missed time is said in the row', async ({ page }) => {
  await open(page);
  await expect(row(page, 'dump-databases').locator('[data-job-note]')).toContainText(/missed .*03:15, the host is not connected/);
});

test('a job is run and stopped from its row', async ({ page }) => {
  await open(page);
  await page.locator('#job-dump-databases-opens').click();
  const button = act(page, 'dump-databases', 'run');
  await expect(button).toHaveText('Run now');
  const at = await button.boundingBox();
  await button.click();
  await expect(button).toHaveText('Stop');
  await expect(row(page, 'dump-databases').locator('[data-job-next]')).toContainText('running');
  await expect(page.locator('#job-dump-databases-opens')).toHaveAttribute('aria-expanded', 'true');
  // The actions change in place.
  expect((await button.boundingBox()).y).toBe(at.y);
  await button.click();
  await expect(button).toHaveText('Run now');
  await expect(row(page, 'dump-databases')).toContainText('by admin');
});

test('a schedule is paused and resumed from its row, by keyboard alone', async ({ page }) => {
  await open(page);
  const job = row(page, 'dump-databases'), pause = act(page, 'dump-databases', 'pause');
  const next = job.locator('[data-job-next]');
  await expect(next).toContainText('03:15');
  await page.locator('#job-dump-databases-opens').press('Enter');
  await expect(job.locator('[data-job-zone]')).toContainText('UTC');
  await pause.press('Enter');
  await expect(pause).toHaveText('Resume');
  await expect(pause).toBeFocused();
  await expect(next).toHaveText('paused');
  await expect(job.locator('[data-job-paused]')).toContainText('by admin');
  // Run now is still there.
  await expect(act(page, 'dump-databases', 'run')).toBeVisible();
  await pause.press('Enter');
  await expect(pause).toHaveText('Pause');
  await expect(next).toContainText('03:15');
  await expect(job.locator('[data-job-paused]')).toHaveCount(0);

  // One that a person runs has no schedule to pause.
  await expect(act(page, 'refresh-posters', 'pause')).toHaveCount(0);
});

test('a refusal is said in the row, and stays when the list is read again', async ({ page }) => {
  await open(page);
  const job = row(page, 'refresh-posters');
  await job.hover();
  await act(page, 'refresh-posters', 'run').click();
  const refusal = job.locator('[data-job-refusal]');
  await expect(refusal).toContainText('is not pulled, so nothing was run.');
  await Promise.all([read(page), page.locator('#stack-jobs-refresh').click()]);
  await expect(refusal).toContainText('is not pulled, so nothing was run.');
  await expect(refusal).toHaveCount(1);
});

test('a job that a nightly schedule runs shows those runs', async ({ page }) => {
  await open(page);
  const job = row(page, 'copy-offsite');
  await expect(job.getByRole('img', { name: 'Succeeded' }).first()).toBeVisible();
  await page.locator('#job-copy-offsite-opens').press('Enter');
  const runs = job.locator('[data-job-run]');
  await expect(runs).toHaveCount(2);
  await expect(runs.nth(0)).toContainText('Succeeded');
  await expect(runs.nth(0)).toContainText('schedule');
  await expect(runs.nth(1)).toContainText('Failed');
  await expect(job).not.toContainText('No runs');
  await runs.nth(0).locator('button[aria-expanded]').press('Enter');
  await expect(runs.nth(0)).toContainText('No log kept');
  await expect(runs.nth(0).locator('.job-log')).toHaveCount(0);
  // What the host still has of a failed job is read when its run is opened.
  await runs.nth(1).locator('button[aria-expanded]').press('Enter');
  await runs.nth(1).locator('.job-log').scrollIntoViewIfNeeded();
  await expect(runs.nth(1)).toContainText('Log unavailable');
});

test('a scheduled save is a row of its own, paused and resumed by keyboard at 390 px', async ({ page }, testInfo) => {
  await page.setViewportSize({ width: 390, height: 900 });
  await open(page);
  await expect(page.locator('[data-save]')).toHaveCount(2);
  const save = page.locator('[data-save="media-sync"]'), opener = page.locator('#save-media-sync-opens'), pause = page.locator('#save-media-sync-pause');
  await expect(save).toContainText('Save · daily 04:30');
  const next = save.locator('[data-job-next]');
  await expect(next).toContainText('04:30');

  await opener.press('Enter');
  await expect(save.locator('[data-save-last]')).toContainText('Last saved');
  await expect(save.locator('[data-job-zone]')).toContainText('UTC');
  await opener.focus();
  await page.keyboard.press('Tab');
  await expect(pause).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(pause).toHaveText('Resume');
  await expect(pause).toBeFocused();
  await expect(next).toHaveText('paused');
  await expect(save.locator('[data-job-paused]')).toContainText('by admin');
  await expect(opener).toHaveAttribute('aria-expanded', 'true');
  // The job of the same name is not paused with it.
  await expect(act(page, 'media-sync', 'pause')).toHaveText('Pause');
  await Promise.all([read(page), page.locator('#stack-jobs-refresh').click()]);
  await expect(pause).toHaveText('Resume');
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
  await page.screenshot({ path: testInfo.outputPath('save-paused-390.png'), fullPage: true, animations: 'disabled' });

  await pause.press('Enter');
  await expect(pause).toHaveText('Pause');
  await expect(next).toContainText('04:30');
  await expect(save.locator('[data-job-paused]')).toHaveCount(0);
});
