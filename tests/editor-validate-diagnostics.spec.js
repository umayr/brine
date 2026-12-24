const fs = require('fs');
const { test, expect } = require('@playwright/test');

const base = () => process.env.BRINE_FIXTURE_BASE_URL;
const shots = process.env.BRINE_SHOT_DIR;

// The fixture's Dill stub reports an evaluator failure with diagnostics for the
// homepage stack only: compose.pkl lines 5 and 3, and modules/shared.pkl line 2.
for (const theme of ['dark', 'light']) {
  for (const [label, viewport] of [['1440', { width: 1440, height: 900 }], ['390', { width: 390, height: 844 }]]) {
    test(`draft validation marks Dill lines (${theme}, ${label})`, async ({ page, context }) => {
      await context.addInitScript(value => localStorage.setItem('theme', value), theme);
      await page.setViewportSize(viewport);
      await page.goto(new URL('/stacks/homepage/edit', base()).href);
      await expect(page.locator('.cm-content')).toBeVisible();
      await page.locator('#validate-btn').click();

      const result = page.locator('#edit-result');
      const problems = page.getByRole('list', { name: 'Problems' });
      const items = problems.getByRole('listitem').filter({ hasText: 'Type mismatch' });
      await expect(items).toHaveCount(3);
      const buttons = items.locator('button.ui-diag-item');
      await expect(buttons).toHaveCount(2);
      // Another file's line comes first, as it has no place in this one.
      await expect(items.nth(0)).toContainText('modules/shared.pkl:2');
      await expect(items.nth(0).locator('button')).toHaveCount(0);
      await expect(items.nth(1)).toContainText('line 3');
      await expect(items.nth(2)).toContainText('line 5');
      // Messages come from Pkl: shown as text, never markup.
      await expect(result).toContainText('<b>not markup</b>');
      await expect(result).toContainText('<img src=x onerror=window.injected=true>');
      await expect(result.locator('img, b')).toHaveCount(0);
      await expect(problems.locator('img, b')).toHaveCount(0);
      expect(await page.evaluate(() => window.injected)).toBeUndefined();
      await expect(page.locator('.cm-brine-problem')).toHaveCount(2);
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);

      await buttons.last().click();
      await expect(page.locator('.cm-activeLine')).toContainText('engine');
      await expect(page.locator('.cm-content')).toBeFocused();
      if (shots) {
        fs.mkdirSync(shots, { recursive: true });
        await page.screenshot({ path: `${shots}/edit-${theme}-${label}.png`, fullPage: true });
      }
    });
  }
}

test('list items are keyboard reachable and F8 steps through marked lines', async ({ page }) => {
  await page.goto(new URL('/stacks/homepage/edit', base()).href);
  await page.locator('#validate-btn').click();
  const buttons = page.getByRole('list', { name: 'Problems' }).locator('button.ui-diag-item').filter({ hasText: 'Type mismatch' });
  await expect(buttons).toHaveCount(2);
  await buttons.nth(0).focus();
  await page.keyboard.press('Enter');
  await expect(page.locator('.cm-activeLine')).toContainText('config {');

  const editor = page.locator('.cm-content');
  await editor.focus();
  await page.keyboard.press('ControlOrMeta+Home');
  await page.keyboard.press('F8');
  await expect(page.locator('.cm-activeLine')).toContainText('config {');
  await page.keyboard.press('F8');
  await expect(page.locator('.cm-activeLine')).toContainText('engine');
  await page.keyboard.press('F8');
  await expect(page.locator('.cm-activeLine')).toContainText('config {');
  await page.keyboard.press('Shift+F8');
  await expect(page.locator('.cm-activeLine')).toContainText('engine');

  // The marks describe the validated draft: editing clears them.
  await page.keyboard.type('x');
  await expect(page.locator('#edit-result')).toContainText('changed since the last check');
  await expect(page.getByRole('list', { name: 'Problems' }).getByText('Type mismatch')).toHaveCount(0);
});

test('plain-text failures are listed with no line, and a new run clears marks', async ({ page }) => {
  await page.goto(new URL('/stacks/homepage/edit', base()).href);
  await page.locator('#validate-btn').click();
  const problems = page.getByRole('list', { name: 'Problems' });
  await expect(problems.getByText('Type mismatch')).toHaveCount(3);
  await page.route('**/web/stacks/homepage/validate', route => route.fulfill({ status: 200, contentType: 'text/html', body: '<div class="ui-alert ui-alert-wrong"><p class="ui-alert-text ui-alert-raw">Draft validation failed:\nplain words</p></div>' }));
  await page.locator('#validate-btn').click();
  await expect(page.locator('#edit-result')).toContainText('plain words');
  await expect(problems.getByText('Type mismatch')).toHaveCount(0);
  await expect(problems.getByRole('listitem').first()).toContainText('no line plain words');
});

test('saved entrypoint validation lists locations without editor controls', async ({ page }) => {
  await page.goto(new URL('/stacks/homepage?tab=compose', base()).href);
  await page.locator('#compose-validate').click();
  const list = page.locator('#compose-diagnostic .ui-diag-list > li');
  await expect(list).toHaveCount(3);
  await expect(page.locator('#compose-diagnostic')).toContainText('Saved entrypoint validation failed');
  await expect(list.nth(0)).toContainText('compose.pkl:5');
  await expect(page.locator('#compose-diagnostic button')).toHaveCount(0);
  await expect(page.locator('#compose-diagnostic img')).toHaveCount(0);
});
