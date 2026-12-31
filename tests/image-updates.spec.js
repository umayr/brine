const { test, expect } = require('@playwright/test');
const { stackPath, webStackPath } = require('./helpers/stack.cjs');

// The rollback fixture's "library" stack has been deployed, and its synthetic
// agent says a newer image exists. No registry is asked. The fixture is this
// file's own: a deploy forgets what a check found, and other specs deploy the
// stack.
const base = process.env.BRINE_IMAGE_UPDATES_BASE_URL;
const overflow = page => page.evaluate(() => document.documentElement.scrollWidth - innerWidth);

// One sign-in for the file: the fixture limits them.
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

const facts = page => page.locator('h1 .ui-opens');
const change = page => page.getByRole('button', { name: 'Change updates' });

for (const theme of ['dark', 'light']) {
  for (const width of [390, 1440]) {
    test(`an update is shown on the stack and the list (${theme}, ${width}px)`, async ({ page }, info) => {
      await page.setViewportSize({ width, height: 900 });
      await page.addInitScript(value => localStorage.setItem('theme', value), theme);
      await open(page, stackPath('library'));
      await facts(page).press('Enter');
      await change(page).press('Enter');
      const line = page.locator('#stack-updates');
      const check = line.getByRole('button', { name: 'Check now' });
      await check.focus();
      await page.keyboard.press('Enter');
      await expect(line).toContainText(/Newer: .*web/);
      await expect(line).toContainText('checked');
      expect(await overflow(page)).toBeLessThanOrEqual(0);
      await page.keyboard.press('Escape');
      // The page's notice and the container's row name it, without a reload.
      await expect(page.locator('#stack-update')).toContainText('Image update waiting');
      await expect(page.locator('#stack-containers [data-usage-service="db"]')).toContainText('newer: 16.3');
      // The newer version opens the row on the button that writes it.
      // The check reads the list again, which can replace the button between the focus and the key.
      const change16 = page.getByRole('button', { name: 'Change db to 16.3' });
      await expect(async () => {
        if (!await change16.isVisible()) await page.locator('#stack-containers [data-usage-service="db"] [data-newer]').press('Enter');
        await expect(change16).toBeFocused({ timeout: 500 });
      }).toPass({ timeout: 10000 });
      expect(await overflow(page)).toBeLessThanOrEqual(0);
      await info.attach('stack', { body: await page.screenshot(), contentType: 'image/png' });
      await page.goto(`${base}/stacks`);
      await expect(page.locator('#stack-row-library [data-stack-update]')).toBeVisible();
      expect(await overflow(page)).toBeLessThanOrEqual(0);
      await info.attach('list', { body: await page.screenshot(), contentType: 'image/png' });
    });
  }
}

test('a read that ends late leaves the keyboard where it is', async ({ page }) => {
  await open(page, stackPath('library'));
  const newer = page.locator('#stack-containers [data-usage-service="db"] [data-newer]');
  await expect(newer).toBeVisible();
  let answer;
  const asked = new Promise(resolve => { answer = resolve; });
  await page.route('**/web/stacks/**/containers', async route => { await asked; await route.continue(); });
  const read = page.waitForRequest('**/web/stacks/**/containers');
  await page.evaluate(() => document.getElementById('stack-containers-refresh').click());
  await read;
  await newer.press('Enter');
  const change = page.getByRole('button', { name: 'Change db to 16.3' });
  await expect(change).toBeFocused();
  await change.evaluate(button => { button.dataset.old = ''; });
  answer();
  await expect(page.locator('[data-old]')).toHaveCount(0);
  await expect(change).toBeFocused();
});

test('checks can be turned off and on by keyboard', async ({ page }, info) => {
  await page.setViewportSize({ width: 390, height: 900 });
  await open(page, '/settings/updates');
  const toggle = page.getByRole('checkbox', { name: 'Check for newer images' });
  for (const on of [false, true]) {
    await toggle.focus();
    await page.keyboard.press('Space');
    await page.getByRole('button', { name: 'Save', exact: true }).press('Enter');
    await expect(page.locator('#updates-result')).toContainText('Saved.');
    await page.reload();
    await expect(toggle).toBeChecked({ checked: on });
  }
  expect(await overflow(page)).toBeLessThanOrEqual(0);
  await toggle.scrollIntoViewIfNeeded();
  await info.attach('settings', { body: await page.screenshot(), contentType: 'image/png' });
});

// One sign-in for all four, as the fixture limits them like Brine does.
test('an owner sets when a stack updates by itself, by keyboard', async ({ page }, info) => {
  await open(page, stackPath('library'));
  const line = page.locator('#stack-update-rule');
  const form = page.locator('#stack-update-rule-form');
  const dialog = page.getByRole('dialog', { name: 'Updates' });
  for (const theme of ['dark', 'light']) {
    for (const width of [390, 1440]) {
      await page.setViewportSize({ width, height: 900 });
      await page.evaluate(value => localStorage.setItem('theme', value), theme);
      await page.reload();
      await facts(page).press('Enter');
      await expect(line).toContainText('By hand');
      await change(page).focus();
      await page.keyboard.press('Enter');
      // Saving no step is refused and keeps the form.
      await form.getByRole('checkbox', { name: 'Same tag' }).focus();
      await page.keyboard.press('Space');
      await form.getByRole('button', { name: 'Save' }).press('Enter');
      await expect(form.getByRole('alert')).toContainText('Choose at least one step');
      await expect(form.getByRole('checkbox', { name: 'Same tag' })).not.toBeChecked();
      await expect(form.getByRole('checkbox', { name: 'Major' })).toHaveCount(0);
      await expect(form.locator('[data-rule-tag]').filter({ hasText: 'db' })).toContainText('it has no patch step');
      await form.getByRole('checkbox', { name: 'Patch' }).focus();
      await page.keyboard.press('Space');
      await form.getByRole('checkbox', { name: 'Sun' }).focus();
      await page.keyboard.press('Space');
      await form.getByLabel('Time zone').fill('Europe/London');
      expect(await overflow(page)).toBeLessThanOrEqual(0);
      await info.attach(`rule form ${theme} ${width}`, { body: await page.screenshot({ path: `.shots/rule-form-${theme}-${width}.png` }), contentType: 'image/png' });
      await form.getByLabel('Time zone').press('Enter');
      await expect(dialog).toBeHidden();
      await expect(change(page)).toBeFocused();
      await expect(line.locator('[data-update-rule-text]')).toBeHidden();
      await line.locator('[data-update-rule]').press('Enter');
      await expect(line.locator('[data-update-rule-text]')).toHaveText('patch; Mon, Tue, Wed, Thu, Fri, Sat 03:00 to 05:00 (Europe/London)');
      expect(await overflow(page)).toBeLessThanOrEqual(0);
      await info.attach(`rule ${theme} ${width}`, { body: await page.screenshot(), contentType: 'image/png' });
      await change(page).press('Enter');
      await form.getByRole('button', { name: 'Turn off' }).press('Enter');
      await expect(line).toContainText('By hand');
    }
  }
});

test('a rule that waits lists what waits, with Update now', async ({ page }, info) => {
  await open(page, '/settings/updates');
  const days = page.getByLabel('A new version waits');
  await days.fill('3');
  await days.press('Enter');
  await expect(page.locator('#updates-result')).toHaveText('Saved.');
  await page.goto(`${base}${stackPath('library')}`);
  await facts(page).click();
  await change(page).click();
  // The test before turned checks off, which forgets what they found, and the
  // reloads below end a request still under way: the check is waited for.
  const checked = page.waitForResponse(response => response.url().endsWith('/library/updates') && response.request().method() === 'POST');
  await page.getByRole('button', { name: 'Check now' }).click();
  await checked;
  const line = page.locator('#stack-update-rule');
  const form = page.locator('#stack-update-rule-form');
  await expect(form.getByLabel('Wait, in days')).toHaveAttribute('placeholder', 'as in Settings (3)');
  await form.getByRole('checkbox', { name: 'Minor' }).check();
  await form.getByRole('button', { name: 'Save' }).click();
  await expect(line).toContainText('waits 3 days, as in Settings');
  for (const theme of ['dark', 'light']) {
    for (const width of [1440, 390]) {
      await page.setViewportSize({ width, height: 900 });
      await page.evaluate(value => localStorage.setItem('theme', value), theme);
      await page.reload();
      await facts(page).click();
      await line.locator('[data-update-rule]').click();
      const waiting = line.locator('[data-update-waiting]');
      await expect(waiting.filter({ hasText: '16.3' })).toContainText(/first seen .*, waits until /);
      await expect(line.getByRole('button', { name: 'Update db to 16.3 now' })).toBeVisible();
      expect(await overflow(page)).toBeLessThanOrEqual(0);
      await line.scrollIntoViewIfNeeded();
      await info.attach(`waiting ${theme} ${width}`, { body: await page.screenshot({ path: `.shots/waiting-${theme}-${width}.png` }), contentType: 'image/png' });
      await page.goto(`${base}/settings/updates`);
      await expect(days).toHaveValue('3');
      expect(await overflow(page)).toBeLessThanOrEqual(0);
      await page.screenshot({ path: `.shots/settings-updates-${theme}-${width}.png` });
      await page.goto(`${base}${stackPath('library')}`);
    }
  }
  // The same tag's Update now is the page's Update, with its review.
  await facts(page).click();
  await line.locator('[data-update-rule]').click();
  await line.getByRole('button', { name: /^Update web now$|^Update db now$/ }).first().press('Enter');
  await expect(page.locator('#plan-result [data-host-update], #plan-result [data-plan-heading]').first()).toBeVisible();
  await page.goto(`${base}/settings/updates`);
  await days.fill('0');
  await days.press('Enter');
  await expect(page.locator('#updates-result')).toHaveText('Saved.');
  await page.goto(`${base}${stackPath('library')}`);
  await facts(page).click();
  await change(page).click();
  await form.getByRole('button', { name: 'Turn off' }).click();
  await expect(line).toContainText('By hand');
});

// Changes the recipe, so it comes after what reads it.
test('a later version is written into the recipe and planned, by keyboard', async ({ page }, info) => {
  await page.setViewportSize({ width: 390, height: 900 });
  await open(page, stackPath('library'));
  await facts(page).click();
  await change(page).click();
  await expect(page.locator('#stack-updates .exact-time')).toBeHidden();
  await page.getByRole('button', { name: 'Check now' }).click();
  await expect(page.locator('#stack-updates')).toContainText('checked just now');
  await page.keyboard.press('Escape');
  const versions = page.locator('#stack-containers [data-usage-service="db"]');
  const opener = versions.locator('.ui-opens-row');
  await expect(async () => { // a key pressed just as the list is drawn again reaches nothing
    if (await opener.getAttribute('aria-expanded') !== 'true') await opener.press('Enter');
    await expect(opener).toHaveAttribute('aria-expanded', 'true', { timeout: 500 });
  }).toPass({ timeout: 10000 });
  await expect(versions).toContainText('16.3, minor');
  await expect(versions).toContainText('17.0, major');
  await expect(versions.getByRole('link', { name: 'Release notes' })).toHaveAttribute('href', 'https://github.com/example/postgres/releases');
  expect(await overflow(page)).toBeLessThanOrEqual(0);
  await info.attach('versions', { body: await page.screenshot(), contentType: 'image/png' });
  await versions.getByRole('button', { name: 'Change db to 16.3' }).focus();
  const answered = page.waitForResponse(`**${webStackPath('library')}/version`);
  await page.keyboard.press('Enter');
  const answer = await answered;
  // What it says instead, when it does not send the page on. The text is gone once it does.
  expect(answer.headers()['hx-redirect'], await answer.text().catch(() => '')).toBe(stackPath('library'));
  await expect(page.locator('#tab-Plan')).toHaveAttribute('aria-selected', 'true', { timeout: 15000 });
  await expect(page.locator('#plan-result [data-plan-heading]')).toBeFocused();
  await expect(page.locator('#panel-Compose')).toContainText('postgres:16.3');
  await info.attach('planned', { body: await page.screenshot(), contentType: 'image/png' });
});
