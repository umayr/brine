const { test, expect } = require('@playwright/test');

test.skip(!process.env.BRINE_CREDENTIAL_FIXTURE_DIR, 'Requires a disposable production credential fixture');
const root = `http://127.0.0.1:${process.env.BRINE_CREDENTIAL_FIXTURE_PORT}`;
const original = 'fixture-only-not-a-secret';
const replacement = 'fixture-updated-password';
const originalToken = 'fixture-only-token';

async function signIn(page, user, password) {
  await page.goto(root + '/login?next=%2Fsettings%2Fgeneral');
  await page.getByLabel('Username').fill(user);
  await page.getByLabel('Password', { exact: true }).fill(password);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await page.waitForURL('**/settings/general');
}

test('General uses one password confirmation, rotates tokens, and revokes old browser sessions on sign-in changes', async ({ browser, request }) => {
  const first = await browser.newContext({ viewport: { width: 390, height: 844 } });
  const second = await browser.newContext();
  const page = await first.newPage();
  const other = await second.newPage();
  const errors = [];
  page.on('pageerror', err => errors.push(err.message));
  const apiStatus = async (token) => (await request.get(root + '/api/stacks', {
    headers: { Authorization: 'Bearer ' + token },
  })).status();

  await signIn(page, 'admin', original);
  await signIn(other, 'admin', original);
  const settings = page.getByRole('navigation', { name: 'Settings sections' });
  await settings.getByRole('link', { name: 'Appearance' }).click();
  await settings.getByRole('link', { name: 'General' }).click();
  await expect(page.getByRole('heading', { name: 'General' })).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(391);
  const api = page.getByRole('region', { name: 'API access' });
  const signin = page.getByRole('region', { name: 'Sign-in' });
  const dialog = page.getByRole('dialog');
  const password = dialog.getByLabel('Current password');
  await expect(page.getByLabel('Current password')).toBeHidden();
  expect((await page.content()).includes(originalToken)).toBe(false);
  const members = page.getByRole('region',{name:'Members'});
  await members.getByLabel('Member username').fill('reader');
  await members.getByLabel('Assigned stacks',{exact:false}).fill('media');
  await members.getByRole('button',{name:'Invite member'}).click();
  await password.fill(original); await dialog.getByRole('button',{name:'Invite member'}).click();
  await expect(members.getByRole('status')).toHaveText('Invitation created.');
  const inviteCode = await members.locator('code').textContent();
  await members.getByRole('button',{name:'Invite member'}).click();
  await dialog.getByRole('button',{name:'Cancel',exact:true}).click();
  await expect(members.locator('code')).toHaveText(inviteCode);
  const invited = await browser.newContext(); const memberPage = await invited.newPage();
  await memberPage.goto(root+'/accept-invitation');
  await memberPage.getByLabel('Invited username').fill('reader'); await memberPage.getByLabel('Invitation code').fill(inviteCode); await memberPage.getByLabel('New password').fill('fixture-members-password');
  await memberPage.getByRole('button',{name:'Accept invitation'}).click(); await expect(memberPage).toHaveURL(root+'/login');
  await memberPage.getByLabel('Username').fill('reader'); await memberPage.getByLabel('Password',{exact:true}).fill('fixture-members-password'); await memberPage.getByRole('button',{name:'Sign in'}).click();
  await expect(memberPage.getByRole('heading',{name:'My stacks'})).toBeVisible(); await expect(memberPage.getByRole('link',{name:'media'})).toHaveAttribute('href','/api/stacks/media/containers');
  expect((await invited.request.get(root+'/settings/general')).status()).toBe(403);
  expect((await invited.request.get(root+'/api/stacks/other/containers')).status()).toBe(403);
  // A member names no paired host, not even on its own stack; owner only.
  for (const p of ['/api/containers?host=abc', '/api/images?host=abc', '/api/stacks/media/containers?host=abc']) expect((await invited.request.get(root+p)).status()).toBe(403);
  await members.getByRole('button',{name:'List members'}).click(); await password.fill(original); await dialog.getByRole('button',{name:'List members'}).click();
  await expect(members.getByRole('listitem')).toContainText('reader · viewer · active');
  const memberKeys = page.getByRole('region',{name:'Scoped API keys'});
  await members.getByLabel('Stack for member key').selectOption('media'); await members.getByRole('button',{name:'Issue one-day inventory key'}).click();
  await expect(dialog).toContainText('stack media'); await expect(dialog).toContainText('for one day'); await password.fill(original); await dialog.getByRole('button',{name:'Create key'}).click();
  await expect(memberKeys.getByRole('status')).toHaveText('Key created.'); const memberToken=await memberKeys.locator('code').textContent();
  expect(await apiStatus(memberToken)).toBe(403);
  await members.getByRole('button',{name:'Issue one-day inventory key'}).click();
  await dialog.getByRole('button',{name:'Cancel',exact:true}).click();
  await expect(memberKeys.locator('code')).toHaveText(memberToken);
  await memberKeys.getByRole('button',{name:'Dismiss'}).click();
  await expect(memberKeys.getByRole('listitem')).toContainText('stack media'); await memberKeys.getByRole('button',{name:'Revoke'}).click();await password.fill(original);await dialog.getByRole('button',{name:'Revoke key'}).click();await expect(memberKeys.getByRole('status')).toHaveText('Key revoked.'); expect(await apiStatus(memberToken)).toBe(401);
  await members.getByRole('button',{name:'Remove',exact:true}).click(); await password.fill(original); await dialog.getByRole('button',{name:'Remove member'}).click();
  await expect(members.getByRole('status')).toHaveText('Member removed. List members to refresh.'); await memberPage.reload(); await expect(memberPage).toHaveURL(/\/login\?/); await invited.close();
  const scoped = page.getByRole('region', {name:'Scoped API keys'});
  // A metrics key has that permission alone.
  await scoped.getByLabel('Read Prometheus metrics').check();
  await scoped.getByLabel('List stacks').check();
  await expect(scoped.getByLabel('Read Prometheus metrics')).not.toBeChecked();
  await scoped.getByLabel('Read Prometheus metrics').check();
  await expect(scoped.getByLabel('List stacks')).not.toBeChecked();
  // Only a metrics key may have no end date, and it is listed as such.
  await scoped.getByLabel('No end date').check();
  await expect(scoped.getByLabel('Expires in days')).toBeDisabled();
  await scoped.getByLabel('List stacks').check();
  await expect(scoped.getByLabel('No end date')).toBeHidden();
  await expect(scoped.getByLabel('Expires in days')).toBeEnabled();
  await scoped.getByLabel('Read Prometheus metrics').check();
  await scoped.getByLabel('No end date').check();
  await scoped.getByRole('button', {name:'Create key'}).click();
  await expect(dialog).toContainText('no end date');
  await password.fill(original);
  await dialog.getByRole('button', {name:'Create key'}).click();
  await expect(scoped.getByRole('status')).toHaveText('Key created.');
  await scoped.getByRole('button', {name:'Dismiss'}).click();
  await scoped.getByRole('button', {name:'List unexpired keys'}).click();
  await password.fill(original);
  await dialog.getByRole('button', {name:'List keys'}).click();
  await expect(scoped.getByRole('list', {name:'Active keys'})).toContainText('metrics:read · no end date');
  await scoped.getByRole('button',{name:'Revoke'}).click();
  await password.fill(original);
  await dialog.getByRole('button', {name:'Revoke key'}).click();
  await expect(scoped.getByRole('status')).toHaveText('Key revoked.');
  await scoped.getByLabel('List stacks').check();
  await scoped.getByRole('button', {name:'Create key'}).click();
  await password.fill(original);
  await dialog.getByRole('button', {name:'Create key'}).click();
  await expect(scoped.getByRole('status')).toHaveText('Key created.');
  const scopedToken = await scoped.locator('code').textContent();
  expect(await apiStatus(scopedToken)).toBe(200);
  expect((await request.get(root+'/api/recipes',{headers:{Authorization:'Bearer '+scopedToken}})).status()).toBe(403);
  await scoped.getByRole('button', {name:'Dismiss'}).click();
  await scoped.getByRole('button', {name:'List unexpired keys'}).click();
  await password.fill(original);
  await dialog.getByRole('button', {name:'List keys'}).click();
  await expect(scoped.getByRole('status')).toHaveText('1 unexpired key.');
  expect((await page.content()).includes(scopedToken)).toBe(false);
  await scoped.getByRole('button',{name:'Revoke'}).click();
  await password.fill(original);
  await dialog.getByRole('button',{name:'Revoke key'}).click();
  await expect(scoped.getByRole('status')).toHaveText('Key revoked.');
  expect(await apiStatus(scopedToken)).toBe(401);
  const reveal = { action: 'show', current_password: original };
  const noCSRF = await first.request.post(root + '/settings/general', { data: reveal });
  expect(noCSRF.status()).toBe(403);
  const bearer = await request.post(root + '/settings/general', {
    headers: { Authorization: 'Bearer ' + originalToken }, data: reveal,
  });
  expect(bearer.status()).toBe(403);

  await api.getByRole('button', { name: 'Show', exact: true }).click();
  await expect(password).toBeFocused();
  await password.fill('incorrect-fixture-password');
  await dialog.getByRole('button', { name: 'Show', exact: true }).click();
  await expect(dialog.getByRole('alert')).toContainText('current password is incorrect');
  await password.fill(original);
  const [revealed] = await Promise.all([
    page.waitForResponse(response => response.url() === root + '/settings/general' && response.request().method() === 'POST'),
    dialog.getByRole('button', { name: 'Show', exact: true }).click(),
  ]);
  expect(revealed.headers()['cache-control']).toBe('no-store');
  await expect(api.getByText(originalToken)).toBeVisible();
  await api.getByRole('button', { name: 'Hide', exact: true }).click();
  await expect(api.getByText(originalToken)).toHaveCount(0);

  await api.getByRole('button', { name: 'Regenerate', exact: true }).click();
  await expect(dialog.getByText('The old token stops working immediately.', { exact: false })).toBeVisible();
  await dialog.getByRole('button', { name: 'Cancel' }).click();
  expect(await apiStatus(originalToken)).toBe(200);
  await api.getByRole('button', { name: 'Regenerate', exact: true }).click();
  await password.fill(original);
  await dialog.getByRole('button', { name: 'Regenerate', exact: true }).click();
  await expect(api.getByRole('status')).toContainText('Token regenerated');
  const token = await api.locator('code').textContent();
  expect(await apiStatus(originalToken)).toBe(401);
  expect(await apiStatus(token)).toBe(200);
  await other.reload();
  await expect(other.getByRole('heading', { name: 'General' })).toBeVisible();

  await signin.getByLabel('Username').fill('updated-admin');
  await signin.getByLabel('New password', { exact: true }).fill(replacement);
  await signin.getByLabel('Confirm new password').fill(replacement);
  await signin.getByRole('button', { name: 'Update', exact: true }).click();
  await expect(dialog).toHaveAccessibleName('Update sign-in?');
  await dialog.getByRole('button', { name: 'Cancel' }).click();
  await expect(signin.getByLabel('Username')).toHaveValue('updated-admin');
  await expect(signin.getByLabel('New password', { exact: true })).toHaveValue(replacement);
  await signin.getByRole('button', { name: 'Update', exact: true }).click();
  await password.fill(original);
  await dialog.getByRole('button', { name: 'Update', exact: true }).click();
  await expect(page).toHaveURL(/\/login\?/);
  await other.reload();
  await expect(other).toHaveURL(/\/login\?/);
  expect(await apiStatus(token)).toBe(200);
  await signIn(page, 'updated-admin', replacement);
  await expect(signin.getByLabel('Username')).toHaveValue('updated-admin');
  expect(errors).toEqual([]);
  await first.close();
  await second.close();
});
