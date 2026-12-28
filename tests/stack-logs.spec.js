const { test, expect } = require('@playwright/test');
const fs = require('node:fs');
const { stackPath } = require('./helpers/stack.cjs');
const base = process.env.BRINE_FIXTURE_BASE_URL;
// The fixture's "observability" stack: grafana and prometheus, two lines each.
const address = query => new URL(`${stackPath('observability')}?tab=logs` + query, base).href;
const lines = page => page.locator('#log-container .log-line:visible');
const names = page => page.locator('#log-container .log-line:visible .log-name').allTextContents();

test('a stack’s logs open together, in time order, and a service can be hidden by keyboard', async ({ page }) => {
  await page.goto(address(''));
  await expect(lines(page)).toHaveCount(4);
  expect(await names(page)).toEqual(['grafana', 'prometheus', 'grafana', 'prometheus']);
  const chip = page.getByRole('group', { name: 'Services shown' }).getByRole('button', { name: 'grafana' });
  await chip.focus();
  await page.keyboard.press('Enter');
  await expect(chip).toHaveAttribute('aria-pressed', 'false');
  await expect(chip).toBeFocused();
  expect(await names(page)).toEqual(['prometheus', 'prometheus']);
  await page.keyboard.press('Enter');
  await page.getByPlaceholder('Filter logs').fill('ready');
  await expect(lines(page)).toHaveCount(2);
});

test('one container is one choice away, links to it keep working, and the choices are kept', async ({ page }) => {
  await page.goto(address('&service=prometheus'));
  await expect(lines(page)).toHaveCount(2);
  await expect(page.locator('#log-container .log-name')).toHaveCount(0);
  await page.locator('#stack-logs-container').selectOption('');
  await expect(lines(page)).toHaveCount(4);
  expect(new URL(page.url()).searchParams.has('service')).toBe(false);

  await page.getByRole('button', { name: 'Options' }).click();
  await page.locator('#times-select').selectOption('utc');
  await expect(lines(page).first().locator('.log-time')).toHaveText('12:00:00.000Z ');
  await page.locator('#wrap-toggle').uncheck();
  await page.goto(new URL('/settings/logs', base).href);
  await expect(page.getByLabel('Times')).toHaveValue('utc');
  await expect(page.getByLabel('Wrap long lines')).not.toBeChecked();
  await page.getByLabel('Times').selectOption('none');
  await page.getByLabel('A stack\'s logs').selectOption('single');
  await page.goto(address(''));
  await expect(lines(page)).toHaveCount(2);
  await expect(page.locator('#stack-logs-container')).toHaveValue('grafana');
  await expect(lines(page).first()).toHaveText('service started');
});

test('a log that lost its connection says so and goes on where it was, ', async ({ page }) => {
  await page.addInitScript(() => {
    window.streams = [];
    const Real = window.EventSource;
    window.EventSource = class extends Real { constructor(url) { super(url); window.streams.push(this); } };
  });
  await page.goto(address('&service=prometheus'));
  const status = page.locator('#log-status');
  await expect(lines(page)).toHaveCount(2);
  await expect(status).toHaveText('live');
  const cut = () => page.evaluate(() => window.streams.at(-1).onerror());
  await cut();
  await expect(status).toHaveText('reconnecting');
  await expect(status).toHaveText('live');
  expect(await page.evaluate(() => new URL(window.streams.at(-1).url).searchParams.getAll('after'))).toEqual([expect.stringMatching(/^2025-01-15T12:00:1\dZ~1~prometheus$/)]);
  // The stream has answered: the two lines are neither repeated nor gone.
  await page.waitForTimeout(1000);
  await expect(lines(page)).toHaveCount(2);
});

async function saved(page) {
  const download = page.waitForEvent('download');
  await page.locator('#log-save button[type="submit"]').click();
  return fs.readFileSync(await (await download).path(), 'utf8');
}

test('the lines shown and a span of time are saved with each line’s time and service', async ({ page }) => {
  await page.goto(address(''));
  await expect(lines(page)).toHaveCount(4);
  await page.getByPlaceholder('Filter logs').fill('ready');
  await page.getByRole('button', { name: 'Options' }).click();
  expect(await saved(page)).toBe('2025-01-15T12:00:10Z grafana | ready\n2025-01-15T12:00:11Z prometheus | ready\n# The 2 lines shown on the page.\n');

  await page.locator('#times-select').selectOption('utc');
  await page.locator('#log-save').getByRole('combobox', { name: 'Save' }).selectOption('range');
  await page.getByLabel('From', { exact: true }).fill('2025-01-15T12:00:00');
  await page.getByLabel('To', { exact: true }).fill('2025-01-15T12:00:05');
  await page.getByRole('checkbox', { name: 'grafana' }).uncheck();
  expect(await saved(page)).toBe('2025-01-15T12:00:01Z prometheus | service started\n# End of logs: 1 lines.\n');
  await expect(page.locator('#log-save-status')).toContainText('Saved. End of logs');
});

for (const colorScheme of ['light', 'dark']) {
  test(`a stack’s logs fit a phone and a desk: ${colorScheme}`, async ({ browser }) => {
    for (const [width, height] of [[1440, 900], [390, 844]]) {
      const page = await browser.newPage({ colorScheme, viewport: { width, height } });
      await page.goto(address(''));
      await expect(lines(page)).toHaveCount(4);
      await page.getByRole('button', { name: 'Options' }).click();
      await page.locator('#log-save').getByRole('combobox', { name: 'Save' }).selectOption('range');
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
      await page.screenshot({ path: `.shots/stack-logs-${colorScheme}-${width}.png`, fullPage: true });
      await page.goto(new URL('/settings/logs', base).href);
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
      await page.screenshot({ path: `.shots/log-settings-${colorScheme}-${width}.png`, fullPage: true });
      await page.close();
    }
  });
}
