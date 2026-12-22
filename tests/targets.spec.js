const { test, expect } = require('@playwright/test');

const local = process.env.BRINE_FIXTURE_BASE_URL;

test.describe('local only', () => {
  test.skip(!local, 'Read-only fixture required');

  test('lists the local target, reachable', async ({ page }) => {
    await page.goto(local + '/targets');
    await expect(page.getByRole('heading', { name: 'Targets', level: 1 })).toBeVisible();
    const nav = page.getByRole('navigation', { name: 'Main navigation', exact: true });
    await expect(nav.getByRole('link', { name: 'Targets', exact: true })).toHaveAttribute('aria-current', 'page');
    const rows = page.locator('tr[data-row]');
    await expect(rows).toHaveCount(1);
    await expect(rows.first()).toContainText('Local');
    await expect(rows.first()).toContainText('docker');
    await expect(rows.first().locator('.ui-badge')).toHaveText('Reachable');
    await expect(rows.first()).toContainText('Configured only; target negotiation and readiness not established');
    await expect(page.getByRole('link', { name: 'Pair target' })).toHaveCount(0);
    await expect(page.getByText('Other machines are paired with Brine')).toBeVisible();
  });

  test('g t and the palette reach Targets from anywhere', async ({ page }) => {
    await page.goto(local + '/images');
    await page.keyboard.press('g');
    await page.keyboard.press('t');
    await expect(page).toHaveURL(local + '/targets');
    await page.goto(local + '/');
    await page.keyboard.press('ControlOrMeta+k');
    await page.locator('#palette-input').fill('targets');
    await page.keyboard.press('Enter');
    await expect(page).toHaveURL(local + '/targets');
  });

  test('Enter on the selected row opens local containers', async ({ page }) => {
    await page.goto(local + '/targets');
    await page.keyboard.press('j');
    await expect(page.locator('tr[data-row]').first()).toHaveAttribute('aria-selected', 'true');
    await page.keyboard.press('Enter');
    await expect(page).toHaveURL(local + '/containers');
  });
});
