const { test, expect } = require('@playwright/test');

// Clear History in Settings > Metrics History, on the hosts history fixture
// (cmd/brine-fixture-hosts --history). Its only samples older than a year are
// the few seeded for this check, so clearing a year deletes exactly those.
// Nothing here reaches a real host.
const base = process.env.BRINE_HOSTS_HISTORY_BASE_URL;
const password = process.env.BRINE_VISUAL_PASSWORD;
test.skip(!base || !password, 'Hosts history fixture required');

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

async function open(browser, path, { theme = 'dark', width = 1440 } = {}) {
  const context = await browser.newContext({ storageState: state, viewport: { width, height: 900 } });
  await context.addInitScript(t => localStorage.setItem('theme', t), theme);
  const page = await context.newPage();
  await page.goto(new URL(path, base).href);
  return { page, context };
}

const noOverflow = async page => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);

test('a year of history is reviewed, then cleared after confirmation', async ({ browser }) => {
  const { page, context } = await open(browser, '/settings/metrics-history');
  const section = page.locator('#metrics-history-clear-section');
  await expect(section).toContainText('Clear history');
  await expect(section.getByLabel('Host')).toContainText('All hosts');
  await section.getByLabel('Older than').selectOption('365');
  await section.getByRole('button', { name: 'Review' }).click();

  // The review comes first: count, range and size, and nothing deleted yet.
  await expect(page).toHaveURL(/\/settings\/metrics-history\/clear\?/);
  await expect(page.locator('#metrics-history-clear-samples')).toHaveText('6');
  await expect(page.locator('#metrics-history-clear')).toContainText('to');
  await expect(page.locator('#metrics-history-clear')).toContainText('MB');
  await expect(page.locator('#metrics-history-clear')).toContainText('does not shrink');
  const confirm = page.getByRole('button', { name: 'Delete 6 samples' });
  await expect(confirm).toBeVisible();
  await page.reload();
  await expect(page.locator('#metrics-history-clear-samples')).toHaveText('6');

  await confirm.click();
  await expect(page.locator('#metrics-history-clear-outcome')).toContainText('History cleared');
  await expect(page.locator('#metrics-history-clear-outcome')).toContainText('Deleted 6 samples');

  // Nothing is left to clear at that age, and no delete is offered.
  await page.goto(new URL('/settings/metrics-history/clear?host=&days=365', base).href);
  await expect(page.locator('#metrics-history-clear-samples')).toHaveText('0');
  await expect(page.getByRole('button', { name: /Delete/ })).toHaveCount(0);
  await expect(page.locator('#metrics-history-clear')).toContainText('Nothing is older than that');

  // Recording continues: the charts still have the last week.
  await page.goto(new URL('/settings/metrics-history', base).href);
  await expect(page.locator('#metrics-history-size')).toContainText('MB');
  await expect(page.getByText('Not recording')).toHaveCount(0);
  await context.close();
});

test('the owner sets how many days are kept, by keyboard', async ({ browser }) => {
  const { page, context } = await open(browser, '/settings/metrics-history');
  const section = page.locator('#metrics-history-keep');
  const days = section.getByLabel('Keep history for');
  const save = async value => {
    await days.fill(value);
    await days.press('Enter');
    await page.getByRole('dialog').getByRole('button', { name: 'Save how long history is kept' }).press('Enter');
    await expect(section).toContainText('Saved.');
  };
  await expect(days).toHaveValue('');
  await save('3650');
  await page.goto(new URL('/settings/metrics-history', base).href);
  await expect(days).toHaveValue('3650');
  await save('');
  await expect(days).toHaveValue('');
  await context.close();
});

test('the clear form fits a phone, in light and dark themes', async ({ browser }) => {
  for (const theme of ['light', 'dark']) {
    const { page, context } = await open(browser, '/settings/metrics-history', { theme, width: 390 });
    await expect(page.locator('#metrics-history-clear-section')).toBeVisible();
    await noOverflow(page);
    await page.screenshot({ path: test.info().outputPath(`clear-${theme}-390.png`), fullPage: true });
    await context.close();
  }
  const { page, context } = await open(browser, '/settings/metrics-history/clear?host=&days=365', { theme: 'light', width: 390 });
  await expect(page.locator('#metrics-history-clear-samples')).toBeVisible();
  await noOverflow(page);
  await page.screenshot({ path: test.info().outputPath('clear-review-light-390.png'), fullPage: true });
  await context.close();
});

test('the clear form lays out at desktop width', async ({ browser }) => {
  const { page, context } = await open(browser, '/settings/metrics-history', { width: 1440 });
  await expect(page.locator('#metrics-history-clear-section')).toBeVisible();
  await noOverflow(page);
  await context.close();
});
