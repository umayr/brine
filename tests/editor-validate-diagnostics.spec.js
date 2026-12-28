const fs = require('fs');
const { test, expect } = require('@playwright/test');
const { stackPath, webStackPath } = require('./helpers/stack.cjs');

const base = () => process.env.BRINE_FIXTURE_BASE_URL;
const shots = process.env.BRINE_SHOT_DIR;

// The fixture's Dill stub reports an evaluator failure with diagnostics for the
// homepage stack only: compose.pkl lines 5 and 3, and modules/shared.pkl line 2.
for (const theme of ['dark', 'light']) {
  for (const [label, viewport] of [['1440', { width: 1440, height: 900 }], ['390', { width: 390, height: 844 }]]) {
    test(`draft validation marks Dill lines (${theme}, ${label})`, async ({ page, context }) => {
      await context.addInitScript(value => localStorage.setItem('theme', value), theme);
      await page.setViewportSize(viewport);
      await page.goto(new URL(`${stackPath('homepage')}/edit`, base()).href);
      await expect(page.locator('.cm-content')).toBeVisible();
      await page.locator('#validate-btn').click();

      const under = page.locator('.ed-under');
      const items = under.locator('.ed-problems > li');
      await expect(items).toHaveCount(3);
      // One line at rest, which opens to the others and Dill's own report.
      await expect(items.nth(1)).toBeHidden();
      await expect(page.locator('#edit-result')).toBeEmpty();
      const more = under.getByRole('button', { name: '2 more' });
      await more.press('Enter');
      await expect(more).toHaveAttribute('aria-expanded', 'true');
      await expect(items.nth(2)).toBeVisible();
      const buttons = items.locator('button.ui-diag-item');
      await expect(buttons).toHaveCount(2);
      // Another file's line comes first, as it has no place in this one.
      await expect(items.nth(0)).toContainText('modules/shared.pkl:2');
      await expect(items.nth(0).locator('button.ui-diag-item')).toHaveCount(0);
      await expect(items.nth(1)).toContainText('line 3');
      await expect(items.nth(2)).toContainText('line 5');
      // Messages come from Pkl: shown as text, never markup.
      await expect(under.locator('pre')).toContainText('<b>not markup</b>');
      await expect(items.nth(1)).toContainText('<img src=x onerror=window.injected=true>');
      await expect(under.locator('img, b')).toHaveCount(0);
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
  await page.goto(new URL(`${stackPath('homepage')}/edit`, base()).href);
  await page.locator('#validate-btn').click();
  await page.getByRole('button', { name: '2 more' }).press('Enter');
  const buttons = page.locator('.ed-problems button.ui-diag-item');
  await expect(buttons).toHaveCount(2);
  await buttons.nth(0).focus();
  await page.keyboard.press('Enter');
  await expect(page.locator('.cm-activeLine')).toContainText('name = ');

  const editor = page.locator('.cm-content');
  await editor.focus();
  await page.keyboard.press('ControlOrMeta+Home');
  await page.keyboard.press('F8');
  await expect(page.locator('.cm-activeLine')).toContainText('name = ');
  await page.keyboard.press('F8');
  await expect(page.locator('.cm-activeLine')).toContainText('engine');
  await page.keyboard.press('F8');
  await expect(page.locator('.cm-activeLine')).toContainText('name = ');
  await page.keyboard.press('Shift+F8');
  await expect(page.locator('.cm-activeLine')).toContainText('engine');

  // The marks describe the validated draft: editing clears them.
  await page.keyboard.type('x');
  await expect(page.locator('.ed-under').getByText('Type mismatch')).toHaveCount(0);
});

test('a failure without a place is listed with no line, and a new run clears marks', async ({ page }) => {
  await page.goto(new URL(`${stackPath('homepage')}/edit`, base()).href);
  await page.locator('#validate-btn').click();
  const problems = page.locator('.ed-problems > li');
  await expect(problems).toHaveCount(3);
  await page.route(`**${webStackPath('homepage')}/validate`, route => route.fulfill({ status: 200, contentType: 'text/html', body: '<span data-problem data-file="" data-line="0"><span>plain words</span></span><pre data-output>the whole report</pre>' }));
  await page.locator('#validate-btn').click();
  await expect(problems).toHaveCount(1);
  await expect(problems.locator('.ui-diag-item')).toHaveText('plain words');
  await expect(page.locator('.cm-brine-problem')).toHaveCount(0);
  await page.getByRole('button', { name: 'Output' }).press('Enter');
  await expect(page.getByText('the whole report')).toBeVisible();
});

test('saved entrypoint validation lists locations without editor controls', async ({ page }) => {
  await page.goto(new URL(`${stackPath('homepage')}?tab=compose`, base()).href);
  await page.locator('#compose-validate').click();
  const found = page.locator('#compose-diagnostic [data-problem]');
  await expect(found).toHaveCount(3);
  const first = page.locator('#compose-diagnostic').getByRole('button', { name: 'compose.pkl:5' });
  await expect(found.nth(1)).toBeHidden();
  await first.press('Enter');
  await expect(found.nth(1)).toBeVisible();
  await expect(page.locator('#compose-diagnostic button')).toHaveCount(1);
  await expect(page.locator('#compose-diagnostic img')).toHaveCount(0);
});
