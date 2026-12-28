const { test, expect } = require('@playwright/test');
const base = process.env.BRINE_VISUAL_BASE_URL;
const password = process.env.BRINE_VISUAL_PASSWORD;

test('one-time pull sends credentials in the POST body and clears the dialog', async ({ page }) => {
  test.skip(!base || !password, 'Requires a disposable authenticated fixture');
  await page.setViewportSize({ width: 390, height: 850 });
  await page.goto(new URL('/login?next=%2Fresources%2Fimages', base).href);
  await page.getByLabel('Username').fill('admin');
  await page.getByLabel('Password').fill(password);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page).toHaveURL(new URL('/resources/images', base).href);
  const marker = 'synthetic-one-time-fixture';
  const registry = 'registry.example.test';
  let release;
  const held = new Promise(resolve => { release = resolve; });
  await page.route('**/web/images/pull', async route => {
    await held;
    await route.fulfill({ contentType: 'text/html', body: '<p>Engine finished reporting pull progress.</p>' });
  });
  await page.getByRole('button', { name: 'Pull image', exact: true }).click();
  const dialog = page.getByRole('dialog', { name: 'Pull image' });
  await dialog.getByText('Private registry').click();
  await dialog.getByLabel('Image reference').fill(`${registry}/team/image:v1`);
  await dialog.getByLabel('Registry host').fill(registry);
  await dialog.getByLabel('Registry username').fill('fixture-user');
  const secret = dialog.getByLabel('Registry password or token');
  await secret.fill(marker);
  const started = page.waitForRequest(r => new URL(r.url()).pathname === '/web/images/pull');
  await dialog.getByRole('button', { name: 'Pull', exact: true }).click();
  const request = await started;
  try {
    expect(request.method()).toBe('POST');
    expect(new URL(request.url()).search).toBe('');
    expect(request.headers()['x-csrf-token']).toBeTruthy();
    expect(new URLSearchParams(request.postData()).get('registry_password')).toBe(marker);
    await expect(secret).toHaveValue('');
    await expect(dialog.getByLabel('Registry username')).toHaveValue('');
    await expect(dialog.getByLabel('Registry host')).toHaveValue('');
  } finally {
    release();
  }
  await expect(dialog.getByRole('status')).toContainText('Engine finished reporting pull progress.');
  await secret.fill(marker);
  await dialog.getByRole('button', { name: 'Cancel', exact: true }).click();
  await page.getByRole('button', { name: 'Pull image', exact: true }).click();
  await expect(secret).toHaveValue('');
});
