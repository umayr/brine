const { createHmac } = require('node:crypto');
const { test, expect } = require('@playwright/test');

// The second factor of the local login, from none to all kinds and back, against
// a fixture of its own. The steps build on each other, and sign in as seldom as
// they can: the fixture limits that.
const base = process.env.BRINE_FACTORS_BASE_URL;
const password = 'fixture-only-not-a-secret';
const overflow = page => page.evaluate(() => document.documentElement.scrollWidth - innerWidth);

// A code works once, so each is of a later step than the one before.
let used = 0;
async function code(secret) {
  let bits = '';
  for (const c of secret) bits += 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'.indexOf(c).toString(2).padStart(5, '0');
  const key = Buffer.from(bits.match(/.{8}/g).map(b => parseInt(b, 2)));
  const now = () => Math.floor(Date.now() / 30000);
  const step = Math.max(used + 1, now() - 1);
  await expect.poll(() => step <= now() + 1, { timeout: 40000, intervals: [1000] }).toBe(true);
  used = step;
  const text = Buffer.alloc(8);
  text.writeBigUInt64BE(BigInt(step));
  const mac = createHmac('sha1', key).update(text).digest();
  return String((mac.readUInt32BE(mac[19] & 15) & 0x7fffffff) % 1000000).padStart(6, '0');
}

async function signIn(page) {
  await page.goto(`${base}/login?next=%2Fsettings%2Fgeneral`);
  await page.getByLabel('Username').fill('admin');
  await page.getByLabel('Password').fill(password);
  await page.getByRole('button', { name: 'Sign in' }).click();
}

async function looks(page, info, name) {
  for (const theme of ['dark', 'light']) {
    for (const width of [390, 1440]) {
      await page.setViewportSize({ width, height: 1000 });
      await page.evaluate(value => { document.documentElement.dataset.theme = value; }, theme);
      expect(await overflow(page), `${name} ${theme} ${width}`).toBeLessThanOrEqual(0);
      await page.screenshot({ path: info.outputPath(`${name}-${theme}-${width}.png`), fullPage: true });
    }
  }
}

test.describe.configure({ mode: 'serial', timeout: 120000 });

let page;
let device;
let secret;
let recovery;
test.beforeAll(async ({ browser }) => {
  page = await browser.newPage();
  device = await page.context().newCDPSession(page);
  await device.send('WebAuthn.enable');
  await device.send('WebAuthn.addVirtualAuthenticator', { options: {
    protocol: 'ctap2', transport: 'internal', hasResidentKey: true, hasUserVerification: true, isUserVerified: true, automaticPresenceSimulation: true,
  } });
});
test.afterAll(() => page.close());

test('one-time codes are added by keyboard, and give recovery codes', async ({}, info) => {
  await signIn(page);
  await expect(page).toHaveURL(`${base}/settings/general`);
  const section = page.getByRole('region', { name: 'Second factor' });
  await expect(section.getByRole('table')).toHaveCount(0);
  await looks(page, info, 'none');
  await section.getByRole('link', { name: 'Add a factor' }).click();

  await expect(page.getByLabel('Current password')).toBeFocused();
  await looks(page, info, 'add');
  await page.keyboard.type('wrong');
  await page.keyboard.press('Enter');
  await expect(page.getByRole('alert')).toContainText('Current password is incorrect');
  await page.getByLabel('Current password').fill(password);
  await page.keyboard.press('Enter');

  const key = page.locator('.factor-key code');
  await expect(key).toHaveText(/^([A-Z2-7]{4} ?){8}$/);
  secret = (await key.textContent()).replaceAll(' ', '');
  expect(await page.getByRole('img', { name: 'QR code' }).evaluate(img => img.decode().then(() => img.naturalWidth > 0))).toBe(true);
  await expect(page.getByLabel('Code the app shows now')).toBeFocused();
  await expect(page.getByLabel('Code the app shows now')).toHaveAttribute('autocomplete', 'one-time-code');
  await looks(page, info, 'codes');
  await page.keyboard.type('000000');
  await page.keyboard.press('Enter');
  await expect(page.getByRole('alert')).toContainText('That did not match');
  await page.keyboard.press('Shift+Tab');
  await page.getByLabel('Name', { exact: true }).fill('Phone');
  await page.getByLabel('Code the app shows now').fill(await code(secret));
  await page.keyboard.press('Enter');

  await expect(page.getByRole('heading', { name: 'Save your recovery codes' })).toBeFocused();
  recovery = await page.locator('.factor-codes li').allTextContents();
  expect(new Set(recovery).size).toBe(10);
  await looks(page, info, 'recovery');
  await page.getByRole('link', { name: 'I have saved them' }).click();
  await expect(section.getByRole('row', { name: /Phone/ })).toContainText('One-time codes');
  await expect(section).toContainText('10 of 10 left');
  expect(await page.content()).not.toContain(secret);
});

test('a passkey is added, confirmed with the factor there is', async ({}, info) => {
  await page.goto(`${base}/settings/second-factor`);
  await expect(page.getByText('A passkey works only at localhost')).toBeVisible();
  await page.getByLabel('Passkey', { exact: true }).check();
  await page.getByLabel('One-time or recovery code you have now').fill(await code(secret));
  await page.keyboard.press('Enter');
  await expect(page.getByRole('button', { name: 'Make the passkey' })).toBeFocused();
  await looks(page, info, 'passkey');
  await page.getByLabel('Name', { exact: true }).fill('Laptop');
  await page.getByRole('button', { name: 'Make the passkey' }).click();
  await expect(page.getByRole('button', { name: 'Check the passkey' })).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(page).toHaveURL(`${base}/settings/general`);
  await expect(page.getByRole('row', { name: /Laptop/ })).toContainText('only at localhost');
  await looks(page, info, 'list');
});

test('sign-in asks for the second factor, and the passkey gives it', async ({}, info) => {
  await page.context().clearCookies();
  await signIn(page);
  await expect(page).toHaveURL(`${base}/login/factor`);
  await expect(page.getByLabel('One-time code')).toBeFocused();
  await expect(page.getByLabel('One-time code')).toHaveAttribute('inputmode', 'numeric');
  await looks(page, info, 'sign-in');
  // Nothing else opens meanwhile.
  await page.goto(`${base}/stacks`);
  await expect(page).toHaveURL(/\/login\?/);
  await page.goto(`${base}/login/factor`);
  await expect(page.getByLabel('One-time code')).toBeFocused();
  await page.keyboard.type('000000');
  await page.keyboard.press('Enter');
  await expect(page.getByRole('alert')).toContainText('That did not match');
  await page.getByRole('button', { name: 'Use a passkey' }).focus();
  await page.keyboard.press('Enter');
  await expect(page).toHaveURL(`${base}/settings/general`);
});

test('a recovery code signs in once', async () => {
  await page.context().clearCookies();
  await signIn(page);
  await page.getByText('Use a recovery code').click();
  await page.getByLabel('Recovery code').fill(recovery[0]);
  await page.keyboard.press('Enter');
  await expect(page).toHaveURL(`${base}/settings/general`);
  await expect(page.getByText('9 of 10 left')).toBeVisible();
});

test('changes ask for a factor, and a switch that was not confirmed goes back', async ({}, info) => {
  const dialog = page.getByRole('dialog');
  const must = page.getByRole('checkbox', { name: 'Require a second factor' });
  await must.focus();
  await page.keyboard.press('Space');
  await expect(dialog.getByLabel('One-time or recovery code')).toBeFocused();
  await looks(page, info, 'dialog');
  await page.keyboard.press('Escape');
  await expect(must).not.toBeChecked();
  await must.focus();
  await page.keyboard.press('Space');
  await dialog.getByRole('button', { name: 'Use a passkey' }).click();
  await expect(dialog).toBeHidden();
  await page.reload();
  await expect(must).toBeChecked();

  await page.getByRole('button', { name: 'New recovery codes' }).click();
  await dialog.getByLabel('One-time or recovery code').fill('aaaa-aaaa-aaaa-aaaa');
  await page.keyboard.press('Enter');
  await expect(dialog.getByRole('alert')).toContainText('That did not match');
  await dialog.getByRole('button', { name: 'Use a passkey' }).click();
  await expect(page.locator('.factor-codes li')).toHaveCount(10);
  recovery = await page.locator('.factor-codes li').allTextContents();
  await expect(page.getByText('10 of 10 left')).toBeVisible();

  await page.getByRole('button', { name: 'Remove Phone' }).click();
  await dialog.getByLabel('One-time or recovery code').fill(recovery[0]);
  await page.keyboard.press('Enter');
  await expect(page.getByRole('row', { name: /Phone/ })).toHaveCount(0);
  await page.getByRole('button', { name: 'Remove Laptop' }).click();
  await dialog.getByLabel('One-time or recovery code').fill(recovery[1]);
  await page.keyboard.press('Enter');
  await expect(dialog.getByRole('alert')).toContainText('The local login must have a second factor');
  await page.keyboard.press('Escape');
});

test('a login that must have a factor opens only the page that adds one', async ({}, info) => {
  const dialog = page.getByRole('dialog');
  const must = page.getByRole('checkbox', { name: 'Require a second factor' });
  const give = async value => {
    await dialog.locator('#factor-confirm').fill(value);
    await page.keyboard.press('Enter');
  };
  await must.click();
  await give(recovery[1]);
  await expect(dialog).toBeHidden();
  await expect(must).not.toBeChecked();
  await page.getByRole('button', { name: 'Remove Laptop' }).click();
  await give(recovery[2]);
  await expect(page.getByRole('row', { name: /Laptop/ })).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'New recovery codes' })).toHaveCount(0);
  await must.click();
  await expect(dialog).toContainText('You are signed out');
  await give(password);
  await expect(page).toHaveURL(`${base}/login`);
  await signIn(page);
  await expect(page).toHaveURL(`${base}/settings/second-factor`);
  await page.goto(`${base}/stacks`);
  await expect(page).toHaveURL(`${base}/settings/second-factor`);
  await looks(page, info, 'must');
  await page.getByRole('button', { name: 'Sign out' }).click();
  await expect(page).toHaveURL(`${base}/login`);
});

test('an address by number offers no passkey and says why', async ({ browser }) => {
  const other = await browser.newPage();
  const numbered = base.replace('localhost', '127.0.0.1');
  await other.goto(`${numbered}/login`);
  await other.getByLabel('Username').fill('admin');
  await other.getByLabel('Password').fill(password);
  await other.getByRole('button', { name: 'Sign in' }).click();
  await expect(other).toHaveURL(`${numbered}/settings/second-factor`);
  await expect(other.getByLabel('Passkey', { exact: true })).toBeDisabled();
  await expect(other.getByText('A passkey needs Brine opened by name over HTTPS')).toBeVisible();
  await other.close();
});
