const { test, expect } = require('@playwright/test');
const root = process.env.BRINE_WEBHOOK_FIXTURE_BASE_URL;
const people = process.env.BRINE_PEOPLE_BASE_URL;

async function signIn(page, base, next) {
  await page.goto(`${base}/login?next=${encodeURIComponent(next)}`);
  // Where a provider is on, the password stands behind it.
  const more = page.locator('.login-more:not([open]) > summary');
  if (await more.count()) await more.click();
  await page.locator('#user').fill('admin');
  await page.locator('#password').fill('fixture-only-not-a-secret');
  await page.locator('#password').press('Enter');
  await page.waitForURL(url => url.pathname !== '/login');
}
const noSidewaysScroll = async page => expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);

test('People names Brine where others are let in', async ({ page }) => {
  test.skip(!root, 'Requires the disposable authenticated webhook fixture');
  await page.setViewportSize({ width: 390, height: 844 });
  await signIn(page, root, '/settings/people');
  // The fixture is on this machine, so its own origin can be Brine's address.
  await page.locator('[aria-controls="let-in"]').click();
  await expect(page.locator('#let-in code').first()).toHaveText(`${root}/login/oidc/callback`);
  await expect(page.locator('#let-in')).toContainText(`--public-url ${root} `);
  await noSidewaysScroll(page);
});

test('An owner gives a person stacks by keyboard, and the stack says who reaches it', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await signIn(page, people, '/settings/people');
  await page.locator('a[href$="sso%3Asam"]').press('Enter');

  const lines = page.locator('[data-access-lines] [data-line]');
  const reaches = page.locator('[data-access-reaches]');
  const save = page.locator('#person-access button[type="submit"], #person-access .ui-save button').first();
  await expect(lines).toHaveCount(0);
  await expect(page.locator('[data-access-none]')).toBeVisible();

  // Each new line starts on a stack that has none yet, and has the focus.
  const add = page.locator('[data-access-add]');
  await add.press('Enter');
  await expect(lines.nth(0).locator('[name="target"]')).toBeFocused();
  await add.press('Enter');
  const chosen = await lines.locator('[name="target"]').evaluateAll(all => all.map(one => one.value));
  expect(new Set(chosen).size).toBe(2);
  await lines.nth(1).locator('[data-access-remove]').press('Enter');
  await expect(lines).toHaveCount(1);
  await expect(lines.nth(0).locator('[data-access-remove]')).toBeFocused();

  await lines.nth(0).locator('[name="target"]').selectOption('all');
  await expect(reaches).toHaveText('Reaches every stack, later ones too');
  await lines.nth(0).locator('[name="target"]').selectOption('stack:local/homepage');
  await expect(reaches).toHaveText('Reaches homepage');
  await lines.nth(0).locator('[name="level"]').selectOption('deploy');
  await noSidewaysScroll(page);
  await save.press('Enter');

  await expect(lines).toHaveCount(1);
  await expect(lines.nth(0).locator('[name="target"]')).toHaveValue('stack:local/homepage');
  await expect(lines.nth(0).locator('[name="level"]')).toHaveValue('deploy');

  await page.goto(`${people}/stacks/local/homepage`);
  await page.locator('[aria-controls="stack-facts"]').press('Enter');
  await page.locator('[aria-controls="stack-access-more"]').press('Enter');
  const reach = page.locator('#stack-access-more tr');
  await expect(reach).toHaveCount(4); // the local owner, Maya, Sam and Ola
  await expect(reach.filter({ has: page.locator('a[href$="sso%3Asam"]') })).toContainText('this stack');
  await noSidewaysScroll(page);
});

test('An owner’s access is limited only when asked', async ({ page }) => {
  await signIn(page, people, '/settings/people/access?handle=sso%3Aola');
  await expect(page.locator('#person-access')).toBeHidden();
  await page.locator('[aria-controls="person-access"]').press('Enter');
  await expect(page.locator('[data-access-add]')).toBeVisible();
});
