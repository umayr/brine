const { test, expect } = require('@playwright/test');
const base = process.env.BRINE_FIXTURE_BASE_URL;

test('container attachments distinguish reported, empty and unavailable data', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 850 });
  await page.goto(new URL('/containers/grafana', base).href);
  const facts = page.locator('#container-details');
  const open = () => page.getByRole('heading', { level: 1 }).getByRole('button').click();
  await open();
  await expect(facts.locator('div', { hasText: 'fixture-net' }).last()).toHaveText(/fixture-net\s*192\.0\.2\.20 2001:db8::20/);
  await expect(facts.locator('div', { hasText: '/var/lib/grafana' }).last()).toHaveText(/\/var\/lib\/grafana\s*fixture-data$/);
  await page.goto(new URL('/containers/prometheus', base).href);
  await open();
  await expect(facts).toContainText('ID');
  await expect(facts).not.toContainText(/networks|mounts/i);
  await page.goto(new URL('/containers/jellyfin', base).href);
  await open();
  await expect(facts).toContainText('Networks not read');
  await expect(facts).toContainText('Mounts not read');
});
