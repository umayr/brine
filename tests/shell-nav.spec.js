const { test, expect } = require('@playwright/test');

const baseURL = process.env.BRINE_FIXTURE_BASE_URL;
test.skip(!baseURL, 'Set BRINE_FIXTURE_BASE_URL to a read-only fixture');

test('every section is reachable on a phone without scrolling the navigation sideways', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(new URL('/settings', baseURL).href);
  const nav = page.getByRole('navigation', { name: 'Main navigation', exact: true });
  expect(await nav.evaluate(n => n.scrollWidth - n.clientWidth)).toBeLessThanOrEqual(0);
  for (const link of await nav.getByRole('link').all()) await expect(link).toBeInViewport({ ratio: 1 });
  const more = nav.getByRole('button', { name: 'More' });
  await expect(more).toHaveAttribute('aria-current', 'true');
  await more.click();
  const sheet = page.getByRole('dialog', { name: 'More pages' });
  for (const link of await sheet.getByRole('link').all()) await expect(link).toBeInViewport({ ratio: 1 });
  await expect(sheet.locator('[aria-current="page"]')).toBeInViewport({ ratio: 1 });
  // Every section of the wide header is on the bar or in the sheet.
  const there = [...await nav.locator('a').evaluateAll(all => all.map(a => a.getAttribute('href'))), ...await sheet.locator('a').evaluateAll(all => all.map(a => a.getAttribute('href')))];
  const wide = await page.locator('.ui-shell-nav a, .ui-shell-more a').evaluateAll(all => all.map(a => a.getAttribute('href')));
  expect(wide.filter(href => !there.includes(href))).toEqual([]);
});

test('the header shows the pages that fit, and keeps the rest behind More', async ({ page }) => {
  // Read in one go: the header fits its links again after each change of width.
  const header = () => page.evaluate(() => {
    const nav = document.querySelector('.ui-shell-nav').getBoundingClientRect();
    const inBar = [...document.querySelectorAll('.ui-shell-nav a')];
    return {
      inBar: inBar.length,
      behind: document.querySelectorAll('#shell-more a').length,
      cut: inBar.some(a => { const box = a.getBoundingClientRect(); return box.right > nav.right + 1 || box.bottom > nav.bottom + 1; }),
      more: !document.querySelector('.ui-shell-more').hidden,
      wide: document.documentElement.scrollWidth > innerWidth,
    };
  });
  await page.setViewportSize({ width: 1600, height: 900 });
  await page.goto(new URL('/', baseURL).href);
  const order = await page.locator('.ui-shell-navrow a').allTextContents();
  const all = order.length;
  const everything = { inBar: all, behind: 0, cut: false, more: false, wide: false };
  await expect.poll(header).toEqual(everything);
  for (const width of [820, 700]) {
    await page.setViewportSize({ width, height: 900 });
    await expect.poll(header).toMatchObject({ cut: false, more: true, wide: false });
    const { inBar, behind } = await header();
    expect(inBar).toBeGreaterThan(0);
    expect(inBar + behind).toBe(all);
    expect(await page.locator('.ui-shell-navrow a').allTextContents()).toEqual(order);
  }
  // The rest is reached by keyboard, and comes back with the room.
  await page.locator('.ui-shell-more > button').press('Enter');
  await expect(page.locator('#shell-more a').last()).toBeVisible();
  await page.setViewportSize({ width: 1600, height: 900 });
  await expect.poll(header).toEqual(everything);
});

test('dark mode and a person\'s own settings are in the menu of the name', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.goto(new URL('/', baseURL).href);
  const theme = () => page.evaluate(() => document.documentElement.dataset.theme);
  const before = await theme();
  const opener = page.locator('[aria-controls="shell-account"]');
  await opener.press('Enter');
  const dark = page.locator('#shell-account [data-theme-toggle]');
  await expect(dark).toBeChecked({ checked: before === 'dark' });
  await dark.press('Space');
  expect(await theme()).not.toBe(before);
  await page.reload();
  await opener.press('Enter');
  await expect(dark).toBeChecked({ checked: before !== 'dark' });
  await expect(page.locator('#shell-account a').first()).toHaveAttribute('href', '/settings');
  await dark.focus();
  await page.keyboard.press('Escape');
  await expect(dark).toBeHidden();
  await expect(opener).toBeFocused();
});

test('a key hint on a filled button is as readable as its label', async ({ page }) => {
  await page.addInitScript(() => localStorage.setItem('theme', 'light'));
  await page.goto(new URL('/stacks', process.env.BRINE_LOCAL_DEPLOY_BASE_URL).href);
  await page.locator('a[href^="/stacks/"]:not([href="/stacks/new"])').first().click();
  const plan = page.locator('#host-plan-button');
  const label = await plan.evaluate(button => getComputedStyle(button).color);
  await expect(plan.locator('.ui-kbd')).toHaveCSS('color', label);
});
