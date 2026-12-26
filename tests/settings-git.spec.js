const { test, expect } = require('@playwright/test');
const crypto = require('node:crypto');
const root = process.env.BRINE_WEBHOOK_FIXTURE_BASE_URL;
test.skip(!root, 'Requires the disposable authenticated webhook fixture');

// A key pair made for this run: the private half as PEM, the public half as a
// known_hosts line.
function syntheticSSH() {
  const { publicKey, privateKey } = crypto.generateKeyPairSync('ed25519');
  const part = b => { const n = Buffer.alloc(4); n.writeUInt32BE(b.length); return Buffer.concat([n, b]); };
  const raw = Buffer.from(publicKey.export({ format: 'jwk' }).x, 'base64url');
  const blob = Buffer.concat([part(Buffer.from('ssh-ed25519')), part(raw)]).toString('base64');
  return { key: privateKey.export({ type: 'pkcs8', format: 'pem' }), hostKey: `git.example.test ssh-ed25519 ${blob}` };
}

async function signIn(page, next) {
  await page.goto(`${root}/login?next=${encodeURIComponent(next)}`);
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL(`**${next}`);
}

test('Git credentials are saved, never shown again, and removed', async ({ page }) => {
  await signIn(page, '/settings/git');  const token = 'synthetic-token-not-a-secret';
  const https = page.getByRole('region', { name: 'Add an HTTPS token' });
  await https.getByLabel('Host', { exact: true }).fill('git.example.test');
  await https.getByLabel('Username', { exact: true }).fill('bot');
  await https.getByLabel('Token', { exact: true }).fill(token);
  await https.getByRole('button', { name: 'Save token' }).click();
  const saved = page.getByRole('region', { name: 'Credentials' });
  await expect(saved).toContainText('HTTPS token');
  expect(await page.content()).not.toContain(token);

  const { key, hostKey } = syntheticSSH();
  const ssh = page.getByRole('region', { name: 'Add an SSH key' });
  await ssh.getByLabel('Host', { exact: true }).fill('git.example.test');
  await ssh.getByLabel('Private key', { exact: true }).fill(key);
  await ssh.getByLabel('Host key', { exact: true }).fill(hostKey);
  await ssh.getByRole('button', { name: 'Show fingerprint' }).click();
  await expect(ssh).toContainText('SHA256:');
  await ssh.getByRole('checkbox', { name: 'These fingerprints are the host\'s' }).check();
  await ssh.getByRole('button', { name: 'Save key' }).click();
  await expect(saved).toContainText('SSH key');
  await expect(saved).toContainText('SHA256:');
  expect(await page.content()).not.toContain('PRIVATE KEY');

  for (const width of [1440, 390]) {
    await page.setViewportSize({ width, height: 1000 });
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
    await page.screenshot({ path: test.info().outputPath(`settings-git-${width}.png`), fullPage: true });
  }

  for (const kind of ['https', 'ssh']) {
    await page.getByRole('button', { name: `Remove git.example.test ${kind}` }).click();
    await page.locator('#confirm-modal').getByRole('button', { name: 'Remove credential' }).click();
    await expect(page.getByRole('button', { name: `Remove git.example.test ${kind}` })).toHaveCount(0);
  }
  await expect(saved).toHaveCount(0);

  // The defaults for new repositories, and back again: others use this server.
  const defaults = page.getByRole('region', { name: 'New repositories and Git stacks' });
  await defaults.getByLabel('Poll interval').fill('9m');
  await defaults.getByLabel('Fetch submodules').focus();
  await page.keyboard.press('Space');
  await defaults.getByLabel('Submodule hosts').fill('modules.example.test');
  await defaults.getByRole('button', { name: 'Save' }).press('Enter');
  await expect(defaults).toContainText('Saved');
  await page.goto(`${root}/stacks/new?source=git`);
  await expect(page.locator('#git-url')).toBeVisible();
  await expect(page.locator('#git-poll')).toHaveValue('9m');
  await expect(page.locator('#git-submodules')).toBeChecked();
  for (const [width, theme] of [[1440, 'light'], [390, 'dark']]) {
    await page.emulateMedia({ colorScheme: theme });
    await page.setViewportSize({ width, height: 1000 });
    await page.goto(`${root}/settings/git`);
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
    await page.screenshot({ path: test.info().outputPath(`defaults-${width}-${theme}.png`), fullPage: true });
  }
  await page.goto(`${root}/settings/git`);
  await defaults.getByLabel('Poll interval').fill('5m');
  await defaults.getByLabel('Fetch submodules').uncheck();
  await defaults.getByLabel('Submodule hosts').fill('');
  await defaults.getByRole('button', { name: 'Save' }).click();
  await expect(defaults).toContainText('Saved');
});

test('A Git push trigger shows what to paste into the forge', async ({ page }) => {
  await signIn(page, '/settings/webhooks');
  await page.goto(`${root}/settings/webhooks#incoming`);
  await page.getByRole('button', { name: 'Add trigger' }).click();
  await page.getByLabel('Name', { exact: true }).fill('Forge push');
  await page.getByLabel('Action', { exact: true }).selectOption({ label: 'Git push' });
  await expect(page.getByLabel('Daily at')).toBeHidden();
  await page.getByRole('button', { name: 'Save', exact: true }).click();
  await expect(page.getByRole('dialog')).toContainText('Git auto-deploy');
  await page.getByRole('button', { name: 'Save trigger' }).click();
  const dialog = page.getByRole('dialog');
  await expect(dialog.getByRole('heading', { name: 'Add this webhook to your forge' })).toBeVisible();
  await expect(dialog).toContainText('/hooks/trg_');
  await expect(dialog).toContainText('Settings → Webhooks');
  await page.screenshot({ path: test.info().outputPath('git-push-secret.png') });
  await dialog.getByRole('button', { name: 'Done', exact: true }).click();
  await expect(page.locator('#hooks-view')).toContainText('Git push');

  // No end date by default; one can be set and taken away again.
  const row = page.getByRole('article', { name: 'Forge push' });
  await expect(row).not.toContainText('Ends');
  for (const [date, ends] of [['2090-01-01T00:00', true], ['', false]]) {
    await row.getByRole('button', { name: 'Edit' }).click();
    await page.getByLabel('Ends', { exact: true }).fill(date);
    await page.getByRole('button', { name: 'Save', exact: true }).click();
    await page.getByRole('button', { name: 'Save trigger' }).click();
    if (ends) await expect(row).toContainText(/Ends .*20(89|90)/);
    else await expect(row).not.toContainText('Ends');
  }
});
