const { test, expect } = require('@playwright/test');
const base = process.env.BRINE_FIXTURE_BASE_URL;

test('local read-only inventory distinguishes attachment and independent engine usage signals', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 850 });
  // The old address of the two lists is the page itself, which opens Images.
  await page.goto(new URL('/resources', base).href);
  await expect(page).toHaveURL(/\/resources\/images$/);
  const tabs = page.getByRole('navigation', { name: 'Resources' });
  await tabs.getByRole('link', { name: 'Networks' }).press('Enter');
  await expect(tabs.getByRole('link', { name: 'Networks' })).toHaveAttribute('aria-current', 'page');
  const line = (list, name) => page.getByRole('region', { name: list }).locator('li[data-row]', { has: page.locator('b', { hasText: new RegExp(`^${name}$`) }) });
  const network = line('Networks', 'fixture-net');
  // One that is used has nothing to say until it is opened.
  await expect(network.locator('.ui-word')).toHaveCount(0);
  await network.locator('.ui-opens-row').click();
  await expect(network.locator('.ui-lines-more')).toContainText('grafana');
  await expect(network.locator('.ui-lines-more')).toContainText('192.0.2.0/24');
  await tabs.getByRole('link', { name: 'Volumes' }).press('Enter');
  await expect(page).toHaveURL(/\/resources\/volumes$/);
  await expect(line('Volumes', 'fixture-data').locator('.ui-word')).toHaveCount(0);
  await expect(line('Volumes', 'fixture-unused').locator('.ui-word')).toHaveText('probably unused');
  await expect(line('Volumes', 'fixture-unknown').locator('.ui-word')).toHaveText('use not known');
  await expect(page.getByRole('button', { name: 'Use not fully known' })).toBeVisible();
  await line('Volumes', 'fixture-unused').locator('.ui-opens-row').click();
  await expect(line('Volumes', 'fixture-unused')).toContainText('not proof that removing it is safe');
  await expect(page.getByRole('button', { name: /prune|remove|delete/i })).toHaveCount(0);
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
  // A volume named by the engine wraps on a phone.
  const fits = await line('Volumes', 'fixture-data').locator('.ui-lines-says b').evaluate(cell => {
    cell.textContent = 'a'.repeat(64);
    return document.querySelector('main').scrollWidth <= document.querySelector('main').clientWidth;
  });
  expect(fits).toBe(true);
  const reload = page.waitForResponse(r => new URL(r.url()).pathname === '/resources/volumes');
  await page.getByRole('link', { name: 'Refresh', exact: true }).click();
  const response = await reload;
  expect(response.headers()['cache-control']).toBe('no-store');
});

test('g i opens Resources, and the palette finds each tab by its name', async ({ page }) => {
  await page.goto(new URL('/', base).href);
  await page.keyboard.press('g');
  await page.keyboard.press('i');
  await expect(page).toHaveURL(/\/resources\/images$/);
  await expect(page.getByRole('navigation', { name: 'Main navigation' }).getByRole('link', { name: 'Resources' })).toHaveAttribute('aria-current', 'page');
  // Each goes to another page than the one before, so that the address tells when it is there.
  for (const name of ['Networks', 'Volumes', 'Images']) {
    await expect(page.locator('html')).toHaveAttribute('data-shell-ready', 'true');
    await page.keyboard.press('ControlOrMeta+k');
    await page.locator('#palette input').fill(name.toLowerCase());
    await expect(page.locator('#palette [role=option]').first()).toContainText(name);
    await page.keyboard.press('Enter');
    await expect(page).toHaveURL(new RegExp(`/resources/${name.toLowerCase()}$`));
  }
});
