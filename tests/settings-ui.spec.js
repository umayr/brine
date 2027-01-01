const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

const baseURL = process.env.BRINE_FIXTURE_BASE_URL;
test.skip(!baseURL, 'Read-only fixture required');
const url = route => new URL(route, baseURL).href;
const noOverflow = page => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth);

test('Live updates shows the interval only while auto-refresh is on and keeps the 5s default', async ({ page }) => {
  await page.goto(url('/settings/live-updates'));
  const auto = page.getByRole('checkbox', { name: 'Auto-refresh' });
  const interval = page.getByLabel('Refresh interval');
  await expect(auto).toBeChecked();
  await expect(interval).toBeVisible();
  await expect(interval).toHaveValue('5');
  await auto.uncheck();
  await expect(interval).toBeHidden();
  expect(await page.evaluate(() => JSON.parse(localStorage.getItem('brine-live-updates')))).toEqual({ enabled: false, interval: 5 });
  await page.reload();
  await expect(auto).not.toBeChecked();
  await expect(interval).toBeHidden();
  await auto.check();
  await expect(interval).toBeVisible();
  await interval.selectOption('30');
  await page.reload();
  await expect(interval).toHaveValue('30');
});

test('Live updates switch is keyboard operable', async ({ page }) => {
  await page.goto(url('/settings/live-updates'));
  const auto = page.getByRole('checkbox', { name: 'Auto-refresh' });
  await auto.focus();
  await page.keyboard.press('Space');
  await expect(auto).not.toBeChecked();
  await expect(page.locator('#interval-row')).toBeHidden();
  await page.keyboard.press('Space');
  await expect(page.locator('#interval-row')).toBeVisible();
});

// The space between the knob and the inside of the track: left, top, right and bottom.
const gaps = switchInput => switchInput.evaluate(el => {
  const track = getComputedStyle(el), knob = getComputedStyle(el, '::before'), rect = el.getBoundingClientRect();
  const moved = knob.transform === 'none' ? 0 : new DOMMatrix(knob.transform).m41;
  const inside = side => rect[side] - 2 * parseFloat(track.borderTopWidth);
  const left = parseFloat(knob.left) + moved, top = parseFloat(knob.top);
  return [left, top, inside('width') - left - parseFloat(knob.width), inside('height') - top - parseFloat(knob.height)];
});

test('a switch keeps the same gap around its knob, on and off', async ({ page }) => {
  for (const [theme, fontSize] of [['light', '16px'], ['dark', '20px']]) {
    await page.addInitScript(value => localStorage.setItem('theme', value), theme);
    await page.goto(url('/settings/live-updates'));
    await page.addStyleTag({ content: `html { font-size: ${fontSize} !important } .ui-switch::before { transition: none !important }` });
    const auto = page.getByRole('checkbox', { name: 'Auto-refresh' });
    for (const [on, disabled] of [[true, false], [false, false], [false, true], [true, true]]) {
      await auto.evaluate((el, state) => { [el.checked, el.disabled] = state; if (!el.disabled) el.focus(); }, [on, disabled]);
      // 2px to the three sides it touches; the fourth also holds its travel, 0.75rem.
      const far = 2 + 0.75 * parseFloat(fontSize), expected = on ? [far, 2, 2, 2] : [2, 2, far, 2];
      (await gaps(auto)).forEach((gap, side) => expect(gap, `${theme} ${fontSize} on=${on} disabled=${disabled} side ${side}`).toBeCloseTo(expected[side], 1));
    }
  }
});

test('Appearance theme and density are segmented controls with pressed state', async ({ page }) => {
  await page.goto(url('/settings'));
  const theme = page.getByRole('group', { name: 'Theme' });
  await expect(theme.getByRole('button')).toHaveText(['System', 'Light', 'Dark']);
  await theme.getByRole('button', { name: 'Dark' }).click();
  await expect(theme.getByRole('button', { name: 'Dark' })).toHaveAttribute('aria-pressed', 'true');
  await expect(theme.getByRole('button', { name: 'System' })).toHaveAttribute('aria-pressed', 'false');
  await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark');
  await expect(page.getByRole('group', { name: 'Density' }).getByRole('button', { name: 'Comfortable' })).toHaveAttribute('aria-pressed', 'true');
});

test('Building blocks and Volumes filter their rows', async ({ page }) => {
  await page.goto(url('/recipes'));
  const filter = page.getByRole('searchbox', { name: 'Filter building blocks' });
  const rows = page.locator('#recipes-body [data-row]');
  const total = await rows.count();
  expect(total).toBeGreaterThan(1);
  await filter.fill('redis');
  await expect(rows.filter({ visible: true })).toHaveCount(1);
  await filter.fill('no-such-snippet');
  await expect(page.locator('#recipes-none')).toBeVisible();
  await filter.fill('');
  await expect(rows.filter({ visible: true })).toHaveCount(total);

  await page.goto(url('/resources/volumes'));
  await page.locator('[data-inventory-view=resources] [data-inventory-search]').fill('fixture-unused');
  await expect(page.locator('#resources-lists [data-row]').filter({ visible: true })).toHaveCount(1);
});

for (const [name, route] of [['appearance', '/settings'], ['live updates', '/settings/live-updates'], ['general', '/settings/general'], ['secrets', '/settings/secrets'], ['variables', '/variables'], ['new stack', '/stacks/new'], ['editor', `${stackPath('homepage')}/edit`], ['snippets', '/recipes'], ['new snippet', '/recipes/new'], ['networks', '/resources/networks'], ['volumes', '/resources/volumes']]) {
  test(`${name} fits a 390px screen in both themes`, async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    for (const theme of ['light', 'dark']) {
      await page.addInitScript(value => localStorage.setItem('theme', value), theme);
      await page.goto(url(route));
      await expect(page.locator('html')).toHaveAttribute('data-theme', theme);
      await expect(page.locator('main')).toBeVisible();
      expect(await noOverflow(page), `${name} ${theme} horizontal overflow`).toBe(true);
    }
  });
}

test('settings rows keep label and control reachable on mobile', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(url('/settings'));
  for (const label of ['Theme', 'Density']) {
    const group = page.getByRole('group', { name: label });
    const box = await group.boundingBox();
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(390);
  }
  const links = page.getByRole('navigation', { name: 'Settings sections' }).getByRole('link');
  await expect(links).toHaveCount(0);
  const toggle = page.getByRole('button', { name: 'Settings', exact: true });
  await toggle.focus();
  await page.keyboard.press('Enter');
  await expect(links).toHaveCount(22);
  await page.keyboard.press('Tab');
  await expect(links.first()).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(toggle).toBeFocused();
  await expect(links).toHaveCount(0);
});
