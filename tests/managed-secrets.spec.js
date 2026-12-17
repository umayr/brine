const { test, expect } = require('@playwright/test');

const base = process.env.BRINE_MANAGED_SECRETS_BASE_URL;
test.skip(!base, 'Requires the managed secrets fixture');

async function open(page) {
  await page.goto(`${base}/login`);
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL((url) => !url.pathname.startsWith('/login'));
  await page.goto(`${base}/stacks/homepage?tab=variables`);
  const panel = page.getByRole('region', { name: 'Secrets', exact: true });
  await panel.scrollIntoViewIfNeeded();
  await expect(panel.getByText('db-password', { exact: true })).toBeVisible();
  return panel;
}

for (const theme of ['light', 'dark']) {
  for (const [size, viewport] of [['desktop', { width: 1280, height: 900 }], ['mobile', { width: 390, height: 844 }]]) {
    test(`secrets panel reads and fits in ${theme} on ${size}`, async ({ page }, info) => {
      await page.setViewportSize(viewport);
      await page.emulateMedia({ colorScheme: theme });
      const panel = await open(page);
      await page.evaluate((mode) => window.setBrineTheme(mode), theme);
      await expect(panel.getByText('Managed by Brine · vault')).toBeVisible();
      await expect(panel.getByText('External', { exact: true })).toBeVisible();
      await expect(panel.getByText('missing', { exact: true })).toBeVisible();
      await panel.getByText('Add or update a binding').click();
      await expect(panel.getByRole('button', { name: 'Save binding' })).toBeVisible();
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
      await panel.screenshot({ path: info.outputPath(`secrets-${theme}-${size}.png`) });
    });
  }
}

test('a binding can be added and removed', async ({ page }) => {
  const panel = await open(page);
  await panel.getByText('Add or update a binding').click();
  await panel.getByLabel('Secret name').fill('api-token');
  await panel.getByLabel('Connection').selectOption('infisical');
  await panel.getByLabel('Infisical key').fill('API_TOKEN');
  await panel.getByRole('button', { name: 'Save binding' }).click();
  // The panel loads when it scrolls into view, which the redirect does not do.
  await panel.scrollIntoViewIfNeeded();
  await expect(panel.getByText('Infisical · (configured folder) / API_TOKEN · current version')).toBeVisible();
  await panel.getByRole('button', { name: 'Remove binding for api-token' }).click();
  await panel.scrollIntoViewIfNeeded();
  await expect(panel.getByText('External', { exact: true })).toBeVisible();
});
