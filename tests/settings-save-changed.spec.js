const { test, expect } = require('@playwright/test');

// Settings → General: a section's Save shows once it differs from what is saved.
const base = process.env.BRINE_VISUAL_BASE_URL;
const password = process.env.BRINE_VISUAL_PASSWORD;
test.skip(!base || !password, 'Requires a disposable authenticated fixture');

const signIn = async page => {
  await page.goto(new URL('/login?next=%2Fsettings%2Fgeneral', base).href);
  await page.locator('#user').fill('admin');
  await page.locator('#password').fill(password);
  await page.locator('#password').press('Enter');
  await page.waitForURL('**/settings/general');
};

test('Save shows for a change, goes when it is put back, and stays after a failed save', async ({ page }) => {
  await signIn(page);
  const range = page.locator('#network-range');
  const save = page.locator('form[hx-post="/settings/general/network-range"] button[type="submit"]');
  await expect(save).toBeHidden();
  await range.fill('10.9.0.0/16');
  await expect(save).toBeVisible();
  await range.fill('');
  await expect(save).toBeHidden();
  // The answer is a page's own, so nothing is saved here.
  let answer = '<div class="ui-alert ui-alert-wrong"><p>Not saved.</p></div>';
  await page.route('**/settings/general/network-range', route => route.fulfill({ contentType: 'text/html', body: answer }));
  await range.fill('10.9.0.0/16');
  await range.press('Tab');
  await page.keyboard.press('Enter');
  await expect(page.locator('#network-range-status')).toContainText('Not saved.');
  await expect(save).toBeFocused();
  answer = '<div class="ui-alert ui-alert-done"><p>Saved.</p></div>';
  await page.keyboard.press('Enter');
  await expect(save).toBeHidden();
  await expect(range).toBeFocused();
  await range.fill('10.8.0.0/16');
  await expect(save).toBeVisible();
});

test('without the script, Save is there from the start', async ({ page }) => {
  await signIn(page);
  await page.route('**/static/vendor/app.js*', route => route.abort());
  await page.reload();
  await expect(page.locator('form[hx-post="/settings/general/network-range"] button[type="submit"]')).toBeVisible();
});
