const { test, expect } = require('@playwright/test');
const { stackPath, webStackPath } = require('./helpers/stack.cjs');

const base = process.env.BRINE_FIXTURE_BASE_URL;
test.skip(!base, 'Read-only fixture required');
const url = route => new URL(route, base).href;
const palette = page => page.locator('#palette');
const paletteInput = page => page.locator('#palette-input');

// The shell binds its keys in a deferred module, and a navigation reports its URL as soon
// as it commits, before that module has run. A key pressed in between is lost, so every
// page is waited on for the shell's own ready mark, not for a delay.
const shellReady = page => expect(page.locator('html')).toHaveAttribute('data-shell-ready', 'true');
const landed = async (page, route) => {
  await expect(page).toHaveURL(url(route));
  await shellReady(page);
};

async function open(page, route, theme = 'dark') {
  await page.addInitScript(value => localStorage.setItem('theme', value), theme);
  await page.goto(url(route));
  await expect(page.locator('html')).toHaveAttribute('data-theme', theme);
  await shellReady(page);
}

async function openPalette(page) {
  await page.keyboard.press('ControlOrMeta+k');
  await expect(palette(page)).toBeVisible();
  await expect(paletteInput(page)).toBeFocused();
}

test('Ctrl/Cmd+K toggles the palette, typing filters and Enter navigates', async ({ page }) => {
  await open(page, '/');
  await expect(palette(page)).toBeHidden();
  await openPalette(page);
  // Empty, it lists a few things: each option says its name and kind.
  await expect(palette(page).getByRole('option', { name: /^Containers page/ })).toBeVisible();
  await paletteInput(page).fill('media');
  // The stack comes first; its containers (found by the stack's name) follow.
  await expect(palette(page).getByRole('option').first()).toHaveAccessibleName('media stack');
  await expect(palette(page).getByRole('option').first()).toHaveAttribute('aria-selected', 'true');
  await page.keyboard.press('Enter');
  await landed(page, stackPath('media'));
  // Toggle closed with the same shortcut.
  await openPalette(page);
  await page.keyboard.press('ControlOrMeta+k');
  await expect(palette(page)).toBeHidden();
  await openPalette(page);
  await page.keyboard.press('Escape');
  await expect(palette(page)).toBeHidden();
});

test('the palette loads on open, not on page load, and arrows move the selection', async ({ page }) => {
  const requests = [];
  page.on('request', request => { if (new URL(request.url()).pathname === '/web/palette') requests.push(request.method()); });
  await open(page, '/stacks');
  await page.waitForTimeout(300);
  expect(requests).toEqual([]);
  await openPalette(page);
  await expect(palette(page).getByRole('option', { name: /homepage/ }).first()).toBeVisible();
  expect(requests).toEqual(['GET']);
  await paletteInput(page).fill('o');
  const options = palette(page).getByRole('option');
  await expect(options.first()).toHaveAttribute('aria-selected', 'true');
  await page.keyboard.press('ArrowDown');
  await expect(options.nth(1)).toHaveAttribute('aria-selected', 'true');
  await expect(paletteInput(page)).toHaveAttribute('aria-activedescendant', 'palette-option-1');
  await page.keyboard.press('ArrowUp');
  await expect(options.first()).toHaveAttribute('aria-selected', 'true');
});

test('page actions come from the DOM: only enabled data-palette-action elements', async ({ page }) => {
  await open(page, '/stacks');
  await openPalette(page);
  await expect(palette(page).getByRole('option', { name: /^New stack action/ })).toBeVisible();
  await paletteInput(page).fill('new stack');
  await expect(palette(page).getByRole('option')).toHaveCount(1);
  await page.keyboard.press('Enter');
  await landed(page, '/stacks/new');

  await open(page, stackPath('homepage'));
  await page.evaluate(() => { document.getElementById('host-plan-button').disabled = true; });
  await openPalette(page);
  await paletteInput(page).fill('plan');
  await expect(palette(page).getByRole('option', { name: /^Plan homepage/ })).toHaveCount(1);
  await expect(palette(page).getByRole('option', { name: 'Plan homepage p' })).toHaveCount(0);
  await page.keyboard.press('Escape');
  await page.evaluate(() => { document.getElementById('host-plan-button').disabled = false; });
  await openPalette(page);
  await paletteInput(page).fill('plan');
  await expect(palette(page).getByRole('option', { name: 'Plan homepage p' })).toHaveCount(1);
});

test('an action typed with a stack presses that stack\'s own button; Teardown is only shown', async ({ page }) => {
  const posts = [];
  page.on('request', request => { if (request.method() === 'POST') posts.push(new URL(request.url()).pathname); });
  const run = async typed => {
    await open(page, '/');
    await openPalette(page);
    await paletteInput(page).fill(typed);
    await expect(palette(page).getByRole('option').first()).toHaveAccessibleName(new RegExp(`^${typed}`, 'i'));
    await page.keyboard.press('Enter');
  };
  await run('restart homepage');
  await landed(page, `${stackPath('homepage')}?tab=plan`);
  await expect.poll(() => posts).toEqual([`${webStackPath('homepage')}/host/plan`]);
  // A later load of the page presses nothing again.
  await page.reload();
  await shellReady(page);
  await run('teardown homepage');
  await landed(page, stackPath('homepage'));
  await expect(page.locator('#host-teardown-button')).toBeFocused();
  await run('logs homepage');
  await landed(page, `${stackPath('homepage')}?tab=logs`);
  await expect(page.locator('#tab-Logs')).toHaveAttribute('aria-selected', 'true');
  expect(posts).toEqual([`${webStackPath('homepage')}/host/plan`]);
});

test('the palette switches the theme', async ({ page }) => {
  // Without the fixed theme of open(), which would hide the change.
  await page.goto(url('/'));
  await shellReady(page);
  const before = await page.locator('html').getAttribute('data-theme');
  await openPalette(page);
  await paletteInput(page).fill('switch theme');
  await page.keyboard.press('Enter');
  await expect(page.locator('html')).toHaveAttribute('data-theme', before === 'dark' ? 'light' : 'dark');
});

test('g then s goes to Stacks and shows a chord hint', async ({ page }) => {
  await open(page, '/');
  await page.keyboard.press('g');
  await expect(page.locator('#chord-hint')).toBeVisible();
  await expect(page.locator('#chord-hint')).toContainText('stacks');
  await page.keyboard.press('s');
  await landed(page, '/stacks');
  await page.keyboard.press('g');
  await page.keyboard.press('c');
  await landed(page, '/containers');
  await page.keyboard.press('g');
  await page.keyboard.press(',');
  await landed(page, '/settings');
  // Hosts is always listed: this machine is a host.
  await page.keyboard.press('g');
  await expect(page.locator('#chord-hint')).toContainText('hosts');
  await page.keyboard.press('h');
  await landed(page, '/hosts');
  await expect(page.locator('#chord-hint')).toBeHidden();
});

test('j/k move the row selection and Enter opens the row', async ({ page }) => {
  await open(page, '/stacks');
  const rows = page.locator('[data-row]');
  await expect(rows).toHaveCount(3);
  await page.keyboard.press('j');
  await expect(rows.nth(0)).toHaveAttribute('aria-selected', 'true');
  await page.keyboard.press('ArrowDown');
  await expect(rows.nth(1)).toHaveAttribute('aria-selected', 'true');
  await expect(rows.nth(0)).not.toHaveAttribute('aria-selected', 'true');
  await page.keyboard.press('j');
  await page.keyboard.press('j'); // stays on the last row
  await expect(rows.nth(2)).toHaveAttribute('aria-selected', 'true');
  await page.keyboard.press('k');
  await expect(rows.nth(1)).toHaveAttribute('aria-selected', 'true');
  const name = await rows.nth(1).getAttribute('data-href');
  await page.keyboard.press('Enter');
  await landed(page, name);
  // Esc returns to the parent list declared by the page.
  await page.keyboard.press('Escape');
  await landed(page, '/stacks');
});

test('selection survives a list refresh', async ({ page }) => {
  await open(page, '/containers');
  const rows = page.locator('[data-row]:visible');
  await expect(rows.first()).toBeVisible();
  await page.keyboard.press('j');
  await page.keyboard.press('j');
  const id = await rows.nth(1).getAttribute('id');
  await expect(page.locator(`#${id}`)).toHaveAttribute('aria-selected', 'true');
  await page.locator('#containers-body').evaluate(body => htmx.trigger(body, 'htmx:abort'));
  await page.evaluate(() => htmx.ajax('GET', '/web/containers', { target: '#containers-body', swap: 'innerHTML' }));
  await expect(page.locator(`#${id}`)).toHaveAttribute('aria-selected', 'true');
});

test('/ focuses the filter and keys are ignored while typing', async ({ page }) => {
  await open(page, '/containers');
  const filter = page.locator('input[data-filter]');
  await expect(filter).toBeVisible();
  await page.keyboard.press('/');
  await expect(filter).toBeFocused();
  await page.keyboard.type('jk?g/s');
  await expect(filter).toHaveValue('jk?g/s');
  await landed(page, '/containers');
  await expect(page.locator('#keys-dialog')).toBeHidden();
  await expect(page.locator('[data-row][aria-selected="true"]')).toHaveCount(0);
  await expect(page.locator('#chord-hint')).toBeHidden();
});

for (const [platform, shown] of [['Linux x86_64', 'Ctrl K'], ['MacIntel', '⌘K']]) test(`the search key is named as on ${platform}`, async ({ page }) => {
  await page.addInitScript(value => Object.defineProperty(navigator, 'platform', { value }), platform);
  await open(page, '/stacks');
  await expect(page.locator('[data-palette-open] .ui-kbd').first()).toHaveText(shown);
});

test('? opens the shortcuts dialog and other keys stay quiet while it is open', async ({ page }) => {
  await open(page, '/stacks');
  await expect(page.locator('[data-row]')).toHaveCount(3);
  await page.keyboard.press('?');
  const dialog = page.locator('#keys-dialog');
  await expect(dialog).toBeVisible();
  await expect(dialog.getByRole('heading', { name: 'Keyboard shortcuts' })).toBeVisible();
  await expect(dialog).toContainText('Search or run');
  await expect(dialog).toContainText('Hosts');
  await page.keyboard.press('j');
  await page.keyboard.press('g');
  await expect(page.locator('[data-row][aria-selected="true"]')).toHaveCount(0);
  await expect(page.locator('#chord-hint')).toBeHidden();
  await page.keyboard.press('Escape');
  await expect(dialog).toBeHidden();
  // Cmd/Ctrl+K does not stack over another open dialog.
  await open(page, '/resources/images');
  await page.getByRole('button', { name: 'Pull image' }).click();
  await expect(page.locator('#pull-modal')).toBeVisible();
  await page.keyboard.press('ControlOrMeta+k');
  await expect(palette(page)).toBeHidden();
});

test('number keys select stack tabs and leave tab arrow keys to the workspace', async ({ page }) => {
  await open(page, stackPath('homepage'));
  const tabs = page.getByRole('tablist', { name: 'Stack sections' }).getByRole('tab');
  await expect(tabs.nth(0)).toHaveAttribute('aria-selected', 'true');
  await page.keyboard.press('2');
  await expect(tabs.nth(1)).toHaveAttribute('aria-selected', 'true');
  await page.keyboard.press('1');
  await expect(tabs.nth(0)).toHaveAttribute('aria-selected', 'true');
  await tabs.nth(0).focus();
  await page.keyboard.press('ArrowRight');
  await expect(tabs.nth(1)).toBeFocused();
  await expect(tabs.nth(1)).toHaveAttribute('aria-selected', 'true');
  await expect(tabs.nth(2)).toHaveAttribute('aria-selected', 'false');
});

test('the code editor and console keep their own keys', async ({ page }) => {
  await open(page, `${stackPath('homepage')}/edit`);
  const editor = page.locator('.cm-content').first();
  await expect(editor).toBeVisible();
  await editor.click();
  await page.keyboard.type('jk/?g');
  await expect(page.locator('#keys-dialog')).toBeHidden();
  await page.keyboard.press('ControlOrMeta+k');
  await expect(palette(page)).toBeVisible();
});

test('settings pages share a side navigation that includes Variables', async ({ page }) => {
  await open(page, '/settings');
  const nav = page.getByRole('navigation', { name: 'Settings sections' });
  await expect(nav.getByRole('link')).toHaveText(['Appearance', 'Live updates', 'Logs', 'People', 'API tokens', 'Agents', 'Git', 'Repositories', 'Catalogs', 'Registries', 'Secrets', 'Variables', 'Groups', 'Updates', 'Reliability', 'Files', 'Alerts', 'Webhooks', 'Metrics history', 'Audit log', 'General', 'Backup']);
  await expect(nav.getByRole('link', { name: 'Appearance', exact: true })).toHaveAttribute('aria-current', 'page');
  await nav.getByRole('link', { name: 'Variables', exact: true }).click();
  await landed(page, '/variables');
  await expect(page.getByRole('heading', { name: 'Variables', exact: true })).toBeVisible();
  await expect(page.getByRole('navigation', { name: 'Settings sections' }).getByRole('link', { name: 'Variables', exact: true })).toHaveAttribute('aria-current', 'page');
  await expect(page.getByRole('navigation', { name: 'More navigation' })).toHaveCount(0);
  await expect(page.locator('.desk-more')).toHaveCount(0);
});

for (const theme of ['dark', 'light']) {
  test(`header and palette are usable at 390px in ${theme}`, async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await open(page, '/stacks', theme);
    const header = page.locator('header.ui-shell');
    await expect(header).toBeVisible();
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
    // Brand and search share the one line; the places are on the bar at the bottom.
    const brand = await page.locator('.ui-shell-brand').boundingBox();
    const trigger = page.getByRole('button', { name: 'Search or run a command' });
    const search = await trigger.boundingBox();
    expect(Math.abs((search.y + search.height / 2) - (brand.y + brand.height / 2))).toBeLessThan(brand.height);
    expect(search.x + search.width).toBeLessThanOrEqual(390);
    expect((await header.boundingBox()).height).toBeLessThanOrEqual(50);
    await expect(page.locator('.ui-shell-more')).toBeHidden();
    const nav = await page.getByRole('navigation', { name: 'Main navigation' }).boundingBox();
    expect(Math.round(nav.y + nav.height)).toBe(844);
    // Palette opens from the trigger and fits the viewport.
    await trigger.click();
    await expect(palette(page)).toBeVisible();
    const panel = await palette(page).locator('.ui-palette').boundingBox();
    expect(panel.x).toBeGreaterThanOrEqual(0);
    expect(panel.x + panel.width).toBeLessThanOrEqual(390);
    await paletteInput(page).fill('observ');
    // Stacks arrive from /web/palette after the palette opens. Until then nothing matches,
    // and Enter is a no-op, so wait for the stack to be listed and selected.
    const first = palette(page).getByRole('option').first();
    await expect(first).toContainText('observability');
    await expect(first).toHaveAttribute('aria-selected', 'true');
    expect((await first.boundingBox()).height).toBeGreaterThanOrEqual(44);
    await page.keyboard.press('Enter');
    await landed(page, stackPath('observability'));
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
  });

  test(`palette renders readable text and the focused option in ${theme} at 1440px`, async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 900 });
    await open(page, '/', theme);
    await openPalette(page);
    await expect(palette(page).getByRole('option', { name: /homepage/ }).first()).toBeVisible();
    const selected = palette(page).locator('.ui-palette-item[aria-selected="true"]');
    const style = await selected.evaluate(el => ({ fg: getComputedStyle(el).color, bg: getComputedStyle(el).backgroundColor, panel: getComputedStyle(el.closest('.ui-palette')).backgroundColor }));
    expect(style.fg).not.toBe('');
    expect(style.bg).not.toBe(style.panel);
    expect(style.fg).not.toBe(style.panel);
    await expect(palette(page).locator('.ui-palette-item[aria-selected="true"]')).toHaveCount(1);
  });
}
