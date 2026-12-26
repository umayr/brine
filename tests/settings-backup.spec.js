const { test, expect } = require('@playwright/test');

const ok = process.env.BRINE_BACKUP_OK_BASE_URL;
const failing = process.env.BRINE_BACKUP_FAILING_BASE_URL;
const unreadable = process.env.BRINE_BACKUP_UNREADABLE_BASE_URL;
const off = process.env.BRINE_VISUAL_BASE_URL;
test.skip(!ok || !failing || !unreadable || !off, 'Requires the disposable authenticated backup fixtures');

async function open(page, base) {
  await page.goto(base + '/login?next=%2Fsettings%2Fbackup');
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL('**/settings/backup');
}
const history = page => page.getByRole('table', { name: 'Backup history, newest first' });
const nowButton = page => page.getByRole('button', { name: 'Back up now', exact: true });

test('Backup is off: the switch opens to the flags, no fabricated data or button', async ({ page }) => {
  await open(page, off);
  await expect(page.locator('main')).toContainText("Brine only, not your apps' data.");
  const lines = page.locator('#backups-off');
  await expect(lines).toBeHidden();
  await page.getByRole('button', { name: 'Backups: Off' }).press('Enter');
  await expect(lines).toBeVisible();
  await expect(lines).toContainText('--backup-dir');
  await expect(lines).toContainText('--backup-keep');
  await expect(lines.getByRole('button', { name: 'Copy the options' })).toBeVisible();
  await expect(nowButton(page)).toHaveCount(0);
  await expect(page.locator('main .ui-state')).toHaveCount(0);
  await expect(page.getByRole('navigation', { name: 'Settings sections' }).getByRole('link', { name: 'Backup' })).toHaveAttribute('aria-current', 'page');
});

test('Configured: schedule, retention, destination and newest-first history; no restore drill control', async ({ page }) => {
  await open(page, ok);
  const facts = page.locator('.ui-rows');
  await expect(facts).toContainText('Every day');
  await expect(facts).toContainText('7 snapshots');
  await expect(facts).toContainText('/srv/backups/brine (synthetic)');
  const rows = history(page).locator('tbody tr');
  await expect(rows).toHaveCount(5);
  await expect(rows.first()).toContainText('brine-20260103T230000');
  await expect(rows.nth(3)).toContainText('the destination is not writable');
  await expect(rows.nth(3).locator('.ui-state')).toHaveText('Failed');
  // Relative time with the exact time revealed on hover.
  const when = rows.first().locator('time[data-relative]');
  await expect(when).toHaveText(/ago/);
  await expect(when).toHaveAttribute('title', /UTC/);
  await when.focus();
  await expect(rows.first().locator('.exact-time')).toBeVisible();
  await expect(page.getByRole('button', { name: /drill/i })).toHaveCount(0);
  // Attention: the fixture's newest scheduled run succeeded, so the queue stays quiet about backups.
  await page.goto(ok + '/attention');
  await expect(page.locator('main')).not.toContainText('Backup failed');
});

test('Back up now succeeds and reports the snapshot', async ({ page }) => {
  await open(page, ok);
  await nowButton(page).click();
  await expect(page.locator('#backup-outcome')).toContainText('Backup succeeded');
  await expect(page.locator('#backup-outcome')).toContainText('brine-synthetic-');
  await page.getByRole('link', { name: 'Reload to see it in history' }).click();
  await expect(history(page).locator('tbody tr')).toHaveCount(6);
  await expect(history(page).locator('tbody tr').first()).toContainText('Manual');
});

test('Busy and failed outcomes are explicit, and a failed scheduled run raises attention', async ({ page }) => {
  await open(page, failing);
  await expect(history(page).locator('tbody tr').first()).toContainText('Failed');
  await page.goto(failing + '/attention');
  await expect(page.locator('main')).toContainText('Backup failed');
  await expect(page.locator('main')).toContainText('Backup overdue');
  await page.goto(failing + '/settings/backup');
  await nowButton(page).click();
  await expect(page.locator('#backup-outcome')).toContainText('Backup already running');
  await expect(page.locator('#backup-outcome')).not.toContainText('succeeded');
  await expect(nowButton(page)).toBeEnabled();
  await nowButton(page).click();
  await expect(page.locator('#backup-outcome')).toContainText('Backup failed');
  await expect(page.locator('#backup-outcome')).toContainText('the destination is not writable');
});

test('Unreadable history is unavailable, never success or empty', async ({ page }) => {
  await open(page, unreadable);
  await expect(page.getByText('History not readable')).toBeVisible();
  await expect(page.locator('main')).not.toContainText('Succeeded');
  await expect(page.locator('main')).not.toContainText('No backups yet');
  await expect(history(page)).toHaveCount(0);
  await page.goto(unreadable + '/attention');
  await expect(page.locator('main')).toContainText('Backup history');
  await expect(page.locator('main')).toContainText('Unavailable');
});

test('Keyboard: palette entry opens Backup and the button is reachable and activates with Enter', async ({ page }) => {
  await open(page, ok);
  await page.goto(ok + '/');
  await page.keyboard.press('ControlOrMeta+k');
  await page.locator('#palette-input').fill('Backup');
  await page.locator('#palette').getByRole('option', { name: /Backup/ }).first().click();
  await expect(page).toHaveURL(/\/settings\/backup$/);
  await nowButton(page).focus();
  await expect(nowButton(page)).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(page.locator('#backup-outcome')).toContainText('Backup succeeded');
});

for (const theme of ['dark', 'light']) {
  test(`390px in the ${theme} theme: cards, no horizontal scroll`, async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await page.addInitScript(value => localStorage.setItem('theme', value), theme);
    await open(page, ok);
    await expect(page.locator('html')).toHaveAttribute('data-theme', theme);
    await expect(nowButton(page)).toBeVisible();
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
    expect(overflow).toBeLessThanOrEqual(0);
    await expect(history(page).locator('thead')).toBeHidden();
    const row = history(page).locator('tbody tr').first();
    await expect(row).toBeVisible();
    const box = await row.boundingBox();
    expect(box.x + box.width).toBeLessThanOrEqual(390);
  });
}

test('Without JavaScript the submit redirects back with a one-shot result', async ({ browser }) => {
  const context = await browser.newContext({ javaScriptEnabled: false });
  const page = await context.newPage();
  await open(page, ok);
  await nowButton(page).click();
  await page.waitForURL('**/settings/backup');
  await expect(page.locator('#backup-outcome')).toContainText('Backup succeeded');
  await page.reload();
  await expect(page.locator('#backup-outcome')).toHaveCount(0);
  await context.close();
});
