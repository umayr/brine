const { test, expect } = require('@playwright/test');
const fs = require('node:fs');
const path = require('node:path');

// Settings → Groups, the stack list by group and a routine of a group, on the
// routines fixture (cmd/brine-fixture-hosts --containers --routines).
const base = process.env.BRINE_ROUTINES_BASE_URL;
const password = process.env.BRINE_VISUAL_PASSWORD;
test.skip(!base || !password, 'Routines fixture required');

const shots = process.env.BRINE_SHOTS_DIR;
async function snap(page, name) { if (shots) { fs.mkdirSync(shots, { recursive: true }); await page.screenshot({ path: path.join(shots, name + '.png'), fullPage: true }); } }
const noSideScroll = async page => expect(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)).toBeLessThanOrEqual(0);

// One sign-in for the file: the fixture limits them.
let cookies;
async function open(page, to) {
  if (cookies) await page.context().addCookies(cookies);
  else {
    await page.goto(new URL('/login', base).href);
    // Where a provider is on, the password stands behind it.
    const more = page.locator('.login-more:not([open]) > summary');
    if (await more.count()) await more.click();
    await page.locator('#user').fill('admin');
    await page.locator('#password').fill(password);
    await page.locator('#password').press('Enter');
    await page.waitForURL(url => url.pathname !== '/login');
    cookies = await page.context().cookies();
  }
  await page.goto(new URL(to, base).href);
}

for (const [theme, width] of [['light', 1440], ['dark', 390]]) {
  test(`a group is made, ordered, shown and made a routine by keyboard (${theme}, ${width}px)`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    await page.addInitScript(t => localStorage.setItem('theme', t), theme);
    const name = `media ${width}`;
    await open(page, '/settings/groups');
    await page.getByLabel('Name', { exact: true }).last().fill(name);
    await page.getByRole('button', { name: 'Add', exact: true }).press('Enter');
    const card = page.getByRole('article', { name });
    // A group without stacks has its choice open.
    await expect(card.getByRole('button', { name: 'Choose stacks' })).toHaveAttribute('aria-expanded', 'true');
    await card.getByRole('checkbox', { name: 'reports' }).press('Space');
    await card.getByRole('checkbox', { name: 'shop' }).press('Space');
    await card.getByRole('button', { name: 'Save stacks' }).press('Enter');
    const members = card.locator('.group-members li');
    await expect(members).toHaveText([/reports/, /shop/]);
    // Until htmx has taken the new form, a submit would load the page instead.
    await expect(card).not.toHaveClass(/htmx-added/);

    // The button keeps the focus through the move.
    const up = card.getByRole('button', { name: 'Move shop up' });
    await up.press('Enter');
    await expect(members).toHaveText([/shop/, /reports/]);
    await expect(up).toBeFocused();
    await noSideScroll(page);
    await snap(page, `groups-${theme}-${width}`);

    await open(page, '/stacks');
    await expect(page.locator('[data-stack-groups]')).toContainText([name, name]);
    await page.getByRole('combobox', { name: 'Group' }).selectOption({ label: name });
    await expect(page).toHaveURL(/group=grp_/);
    await expect(page.locator('[data-stack]')).toHaveCount(2);
    // Not said again on each row of the group.
    await expect(page.locator('[data-stack-groups]')).toHaveCount(0);
    await page.getByRole('button', { name: 'By group' }).press('Enter');
    await expect(page).toHaveURL(/gather=1/);
    await expect(page.locator('.ui-tv-group, .ui-stacks-group')).toHaveText([name]);
    await noSideScroll(page);
    await snap(page, `groups-stacks-${theme}-${width}`);
    // Kept by the browser for an address without it.
    await page.goto(new URL('/stacks', base).href);
    await expect(page.getByRole('button', { name: 'By group' })).toHaveAttribute('aria-pressed', 'true');

    await page.locator('.stacks-group-run').getByRole('link', { name: 'Stop' }).press('Enter');
    await expect(page.locator('[data-step="0"] [data-step-stacks] [data-chip]')).toHaveText(['shop', 'reports']);
    await expect(page.locator('#action-0')).toHaveValue('stop');
    await noSideScroll(page);
    await snap(page, `groups-routine-${theme}-${width}`);

    await open(page, '/settings/groups');
    await page.getByRole('button', { name: `Remove group ${name}` }).press('Enter');
    await expect(page.locator('#confirm-modal')).toContainText('No stack is removed');
    await page.locator('#confirm-modal').getByRole('button', { name: 'Remove group' }).press('Enter');
    await expect(page.getByRole('article', { name })).toHaveCount(0);
  });
}
