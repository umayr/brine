const { test, expect } = require('@playwright/test');

// The rollback fixture's "library" stack has been deployed, and its synthetic
// agent says a newer image exists. No registry is asked.
const base = process.env.BRINE_ROLLBACK_BASE_URL;
const overflow = page => page.evaluate(() => document.documentElement.scrollWidth - innerWidth);

// One sign-in for the file: the fixture limits them, and other specs sign in to
// it too.
let cookies;
async function open(page, path) {
  if (cookies) {
    await page.context().addCookies(cookies);
    await page.goto(`${base}${path}`);
    return;
  }
  await page.goto(`${base}/login?next=${encodeURIComponent(path)}`);
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL(`**${path}`);
  cookies = await page.context().cookies();
}

test.describe.configure({ mode: 'serial' });

for (const theme of ['dark', 'light']) {
  for (const width of [390, 1440]) {
    test(`an update is shown on the stack and the list (${theme}, ${width}px)`, async ({ page }, info) => {
      await page.setViewportSize({ width, height: 900 });
      await page.addInitScript(value => localStorage.setItem('theme', value), theme);
      await open(page, '/stacks/library');
      await page.locator('#stack-details > summary').click();
      const line = page.locator('#stack-updates');
      const check = line.getByRole('button', { name: 'Check now' });
      await check.focus();
      await page.keyboard.press('Enter');
      await expect(line).toContainText('update available');
      await expect(line).toContainText('web');
      await expect(line).toContainText('checked');
      expect(await overflow(page)).toBeLessThanOrEqual(0);
      await info.attach('stack', { body: await page.screenshot(), contentType: 'image/png' });
      await page.goto(`${base}/stacks`);
      await expect(page.locator('#stack-row-library [data-stack-update]')).toBeVisible();
      expect(await overflow(page)).toBeLessThanOrEqual(0);
      await info.attach('list', { body: await page.screenshot(), contentType: 'image/png' });
    });
  }
}

test('checks can be turned off and on by keyboard', async ({ page }, info) => {
  await page.setViewportSize({ width: 390, height: 900 });
  await open(page, '/settings/general');
  const toggle = page.getByRole('checkbox', { name: 'Check for newer images' });
  for (const on of [false, true]) {
    await toggle.focus();
    await page.keyboard.press('Space');
    await expect(page.locator('#image-updates-status')).toHaveText('Saved.');
    await page.reload();
    await expect(toggle).toBeChecked({ checked: on });
  }
  expect(await overflow(page)).toBeLessThanOrEqual(0);
  await toggle.scrollIntoViewIfNeeded();
  await info.attach('settings', { body: await page.screenshot(), contentType: 'image/png' });
});

// One sign-in for all four, as the fixture limits them like Brine does.
test('an owner sets when a stack updates by itself, by keyboard', async ({ page }, info) => {
  await open(page, '/stacks/library');
  const line = page.locator('#stack-update-rule');
  const edit = line.locator('summary');
  for (const theme of ['dark', 'light']) {
    for (const width of [390, 1440]) {
      await page.setViewportSize({ width, height: 900 });
      await page.evaluate(value => localStorage.setItem('theme', value), theme);
      await page.reload();
      await page.locator('#stack-details > summary').click();
      await expect(line).toContainText('By itself: off');
      await edit.focus();
      await page.keyboard.press('Enter');
      // Saving no step is refused and keeps the form.
      await line.getByRole('checkbox', { name: 'Same tag' }).focus();
      await page.keyboard.press('Space');
      await line.getByRole('button', { name: 'Save' }).press('Enter');
      await expect(line.getByRole('alert')).toContainText('Choose at least one step');
      await expect(line.getByRole('checkbox', { name: 'Same tag' })).not.toBeChecked();
      await expect(line.getByRole('checkbox', { name: 'Major' })).toHaveCount(0);
      await line.getByRole('checkbox', { name: 'Patch' }).focus();
      await page.keyboard.press('Space');
      await line.getByRole('checkbox', { name: 'Sun' }).focus();
      await page.keyboard.press('Space');
      await line.getByLabel('Time zone').fill('Europe/London');
      expect(await overflow(page)).toBeLessThanOrEqual(0);
      await line.scrollIntoViewIfNeeded();
      await info.attach(`rule form ${theme} ${width}`, { body: await page.screenshot(), contentType: 'image/png' });
      await line.getByLabel('Time zone').press('Enter');
      await expect(line).toContainText('By itself: patch; Mon, Tue, Wed, Thu, Fri, Sat 03:00 to 05:00 (Europe/London)');
      await expect(edit).toBeFocused();
      expect(await overflow(page)).toBeLessThanOrEqual(0);
      await info.attach(`rule ${theme} ${width}`, { body: await page.screenshot(), contentType: 'image/png' });
      await page.keyboard.press('Enter');
      await line.getByRole('button', { name: 'Turn off' }).press('Enter');
      await expect(line).toContainText('By itself: off');
    }
  }
});

// Changes the recipe, so it comes after what reads it.
test('a later version is written into the recipe and planned, by keyboard', async ({ page }, info) => {
  await page.setViewportSize({ width: 390, height: 900 });
  await open(page, '/stacks/library');
  await page.locator('#stack-details > summary').click();
  await page.getByRole('button', { name: 'Check now' }).click();
  const versions = page.locator('#stack-versions');
  await expect(versions).toContainText('minor 16.3');
  await expect(versions).toContainText('major 17.0');
  await expect(versions.getByRole('link', { name: 'Release notes' })).toHaveAttribute('href', 'https://github.com/example/postgres/releases');
  expect(await overflow(page)).toBeLessThanOrEqual(0);
  await info.attach('versions', { body: await page.screenshot(), contentType: 'image/png' });
  await versions.getByRole('button', { name: 'Change db to 16.3' }).focus();
  await page.keyboard.press('Enter');
  await expect(page.locator('#tab-Plan')).toHaveAttribute('aria-selected', 'true');
  await expect(page.locator('#plan-result [data-plan-heading]')).toBeFocused();
  await expect(page.locator('#panel-Compose')).toContainText('postgres:16.3');
  await info.attach('planned', { body: await page.screenshot(), contentType: 'image/png' });
});
