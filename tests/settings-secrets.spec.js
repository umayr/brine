const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

const base = process.env.BRINE_PROVIDERS_BASE_URL;
test.skip(!base, 'Requires the provider form fixture');

const password = 'fixture-only-not-a-secret';

async function signIn(page) {
  await page.goto(`${base}/login?next=${encodeURIComponent('/settings/secrets')}`);
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill(password);
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL('**/settings/secrets');
}

// The fake servers' addresses and authorities, and their fixed credentials.
async function providers(page) {
  return page.evaluate(() => fetch('/fixture/providers').then((r) => r.json()));
}

test('a Vault and an Infisical connection are added, changed and removed, and bound', async ({ page }) => {
  await signIn(page);
  const config = await providers(page);
  const section = page.getByRole('region', { name: 'Connections' });
  const form = page.locator('#add-provider');

  // Add a Vault connection.
  await page.getByRole('button', { name: 'Add provider' }).click();
  await form.getByLabel('Name', { exact: true }).fill('vault');
  await form.locator('#provider-vault').getByLabel('Address', { exact: true }).fill(config.vault.url);
  await form.locator('#provider-vault').getByLabel('Path prefix', { exact: true }).fill('app/team');
  await form.locator('#provider-vault').getByLabel('Token', { exact: true }).fill(config.vault.token);
  await form.getByLabel('Certificate authority', { exact: true }).fill(config.vault.ca);
  await form.getByLabel('Current password', { exact: true }).fill(password);
  await form.getByRole('button', { name: 'Add', exact: true }).click();
  await expect(section.getByRole('heading', { name: 'vault' })).toBeVisible();

  // Add an Infisical connection.
  await page.getByRole('button', { name: 'Add provider' }).click();
  await form.getByRole('tab', { name: 'Infisical' }).click();
  await form.getByLabel('Name', { exact: true }).fill('infisical');
  await form.locator('#provider-infisical').getByLabel('Address', { exact: true }).fill(config.infisical.url);
  await form.locator('#provider-infisical').getByLabel('Project ID', { exact: true }).fill('proj');
  await form.locator('#provider-infisical').getByLabel('Environment', { exact: true }).fill('prod');
  await form.locator('#provider-infisical').getByLabel('Folder', { exact: true }).fill('/');
  await form.locator('#provider-infisical').getByLabel('Client ID', { exact: true }).fill(config.infisical.client_id);
  await form.locator('#provider-infisical').getByLabel('Client secret', { exact: true }).fill(config.infisical.client_secret);
  await form.getByLabel('Certificate authority', { exact: true }).fill(config.infisical.ca);
  await form.getByLabel('Current password', { exact: true }).fill(password);
  await form.getByRole('button', { name: 'Add', exact: true }).click();
  await expect(section.getByRole('heading', { name: 'infisical' })).toBeVisible();
  await expect(section.getByText('from the policy file')).toHaveCount(0);

  // Change the Vault connection's path prefix, keeping the address, so the
  // credential need not be given again.
  await section.locator('article').filter({ hasText: 'vault' }).getByRole('button', { name: 'Change' }).click();
  await expect(form.getByRole('heading', { name: 'Change vault' })).toBeVisible();
  await form.locator('#provider-vault').getByLabel('Path prefix', { exact: true }).fill('app/prod');
  await form.getByLabel('Current password', { exact: true }).fill(password);
  await form.getByRole('button', { name: 'Save', exact: true }).click();
  await expect(section.getByText('kv/app/prod')).toBeVisible();

  // Change the Infisical connection's folder: its own field is filled too.
  await section.locator('article').filter({ hasText: 'infisical' }).getByRole('button', { name: 'Change' }).click();
  await form.locator('#provider-infisical').getByLabel('Folder', { exact: true }).fill('/app');
  await form.getByLabel('Current password', { exact: true }).fill(password);
  await form.getByRole('button', { name: 'Save', exact: true }).click();
  await expect(section.getByText('proj / prod / /app')).toBeVisible();

  // Bind a stack's secret to each: api-token to Vault, db-password to Infisical.
  await page.goto(`${base}${stackPath('homepage')}?tab=variables`);
  const panel = page.getByRole('region', { name: 'Secrets', exact: true });
  await panel.scrollIntoViewIfNeeded();
  await panel.getByLabel('Bind api-token to a provider').click();
  let binding = panel.locator('form[data-binding-form]').filter({ visible: true });
  await binding.getByLabel('Connection').selectOption('vault');
  await binding.getByLabel('Vault relative path').fill('app/token');
  await binding.getByLabel('Vault property').fill('API_TOKEN');
  await binding.getByRole('button', { name: 'Save binding' }).click();
  await panel.scrollIntoViewIfNeeded();
  await expect(panel.getByText('Managed by Brine · vault')).toBeVisible();

  await panel.getByLabel('Bind db-password to a provider').click();
  binding = panel.locator('form[data-binding-form]').filter({ visible: true });
  await binding.getByLabel('Connection').selectOption('infisical');
  await binding.getByLabel('Infisical folder').fill('/');
  await binding.getByLabel('Infisical key').fill('DB_PASSWORD');
  await binding.getByRole('button', { name: 'Save binding' }).click();
  await panel.scrollIntoViewIfNeeded();
  await expect(panel.getByText('Managed by Brine · infisical')).toBeVisible();

  // Removing the Infisical connection, which the db-password binding now uses,
  // is refused and names the stack.
  page.on('dialog', () => { throw new Error("the browser's own dialog"); });
  const confirmRemove = () => page.locator('#confirm-modal').getByRole('button', { name: 'Remove connection' }).click();
  await page.goto(`${base}/settings/secrets`);
  const infisicalRow = section.locator('article').filter({ hasText: 'infisical' });
  await infisicalRow.getByRole('button', { name: 'Remove infisical' }).click();
  await confirmRemove();
  await expect(infisicalRow).toContainText('homepage');

  // Unbind, then remove it.
  await page.goto(`${base}${stackPath('homepage')}?tab=variables`);
  await panel.scrollIntoViewIfNeeded();
  await panel.getByRole('button', { name: 'Remove binding for db-password' }).click();
  await page.goto(`${base}/settings/secrets`);
  await section.locator('article').filter({ hasText: 'infisical' }).getByRole('button', { name: 'Remove infisical' }).click();
  await confirmRemove();
  await expect(section.getByRole('heading', { name: 'vault' })).toBeVisible();
  await expect(section.getByRole('heading', { name: 'infisical' })).toHaveCount(0);

  // The credential is never on the page.
  await expect(page.getByText(config.vault.token)).toHaveCount(0);
});
