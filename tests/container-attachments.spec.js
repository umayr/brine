const { test, expect } = require('@playwright/test');
const base = process.env.BRINE_FIXTURE_BASE_URL;

test('container attachments distinguish reported, empty and unavailable data', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 850 });
  await page.goto(new URL('/containers/grafana', base).href);
  const networks = page.getByRole('region', { name: 'Network attachments' });
  const mounts = page.getByRole('region', { name: 'Mount attachments' });
  await expect(networks).toContainText('fixture-net · IPv4 192.0.2.20 · IPv6 2001:db8::20');
  await expect(mounts).toContainText('/var/lib/grafana · volume · fixture-data · Read/write');
  await page.goto(new URL('/containers/prometheus', base).href);
  await expect(networks).toContainText('No network attachments reported.');
  await expect(mounts).toContainText('No mount attachments reported.');
  await page.goto(new URL('/containers/jellyfin', base).href);
  await expect(networks).toContainText('Network attachments unavailable.');
  await expect(mounts).toContainText('Mount attachments unavailable.');
});
