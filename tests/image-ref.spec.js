const { test, expect } = require('@playwright/test');

const base = process.env.BRINE_HOSTS_CONTAINERS_BASE_URL;
test.skip(!base, 'Requires the hosts fixture');

const digest = '0123456789abcdef'.repeat(4);
const whole = `ghcr.io/example/scheduled-backup-runner:3.20.1@sha256:${digest}`;

test('a long image reference fits a phone, shows whole on focus and is copied whole', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(`${base}/login`);
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL(url => !url.pathname.startsWith('/login'));
  await page.goto(`${base}/containers`);
  await page.getByRole('link', { name: 'local-cron', exact: true }).click();
  const ref = page.locator('.ui-meta .ui-image-ref').first();
  const rest = ref.locator('.ui-image-ref-rest');
  const fits = () => page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth);
  await expect(rest).toHaveCSS('font-size', '0px');
  expect(await fits()).toBe(true);
  // Selecting it, as a click or tap does, takes the whole reference.
  expect(await ref.evaluate(el => { const s = getSelection(); s.selectAllChildren(el); return s.toString(); })).toBe(whole);
  await ref.focus();
  await expect(rest).not.toHaveCSS('font-size', '0px');
  expect(await fits()).toBe(true);
});
