const fs = require('fs');
const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

const base = () => process.env.BRINE_FIXTURE_BASE_URL;
const shots = process.env.BRINE_SHOT_DIR;
const HEAD = 'amends "package://pkg.ushd.ca/dill@0.32.0#/dill.pkl"\n\n';
const service = body => `${HEAD}name = "media"\nengine = "docker"\nservices {\n  ["web"] {\n    ${body}\n  }\n}\n`;

async function open(page, path = `${stackPath('homepage')}/edit`) {
  await page.goto(new URL(path, base()).href);
  await expect(page.locator('.cm-content').first()).toBeVisible();
}

// Put a draft in the editor with the cursor at `|`.
async function draft(page, marked) {
  await page.evaluate(text => {
    const view = window._pklView, at = text.indexOf('|');
    view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: text.replace('|', '') }, selection: { anchor: at }, scrollIntoView: true });
    view.focus();
  }, marked);
}

const list = page => page.locator('.cm-tooltip-autocomplete');
const rows = page => list(page).locator('li[role="option"]');
const selected = page => list(page).locator('li[aria-selected="true"]');
const line = page => page.evaluate(() => window._pklView.state.doc.lineAt(window._pklView.state.selection.main.head).text);
const text = page => page.evaluate(() => window._pklView.state.doc.toString());
const shot = async (page, name) => {
  if (!shots) return;
  fs.mkdirSync(shots, { recursive: true });
  await page.screenshot({ path: `${shots}/${name}.png` });
};
const fits = page => page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth);

test('typing a word picks the first row, and Enter takes it', async ({ page }) => {
  await open(page);
  await draft(page, service('image = "nginx"\n      |'));
  await page.keyboard.type('rest');
  await expect(selected(page)).toContainText('restart');
  await page.keyboard.press('Enter');
  // The values follow at once.
  await expect(rows(page).filter({ hasText: 'unless-stopped' })).toBeVisible();
  await page.keyboard.type('unl');
  await page.keyboard.press('Enter');
  expect(await line(page)).toContain('restart = "unless-stopped"');
});

test('Enter onto an empty row lists what comes next with nothing picked', async ({ page }) => {
  await open(page);
  await draft(page, service('image = "nginx"|'));
  await page.keyboard.press('Enter');
  await expect(rows(page).first()).toContainText('ports');
  await expect(selected(page)).toHaveCount(0);
  // One line for each setting: no help, no headings.
  await expect(list(page).locator('.ed-opt-help').first()).toBeHidden();
  await expect(list(page).locator('completion-section').first()).toBeHidden();
  await shot(page, 'next-step');
  // Enter again is a blank line, and no list.
  const before = (await text(page)).split('\n').length;
  await page.keyboard.press('Enter');
  await expect(list(page)).toHaveCount(0);
  expect((await text(page)).split('\n').length).toBe(before + 1);
  await expect(page.locator('.ed-ghost')).toContainText('ports, environment, mounts?');
});

test('the arrows pick from the list, and Esc closes it', async ({ page }) => {
  await open(page);
  await draft(page, service('image = "nginx"|'));
  await page.keyboard.press('Enter');
  await expect(rows(page).first()).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(list(page)).toHaveCount(0);
  await page.keyboard.press('Enter');
  await expect(list(page)).toHaveCount(0);
  await page.keyboard.type('x');
  await page.keyboard.press('Backspace');
  await draft(page, service('image = "nginx"|'));
  await page.keyboard.press('Enter');
  await expect(rows(page).first()).toBeVisible();
  await page.keyboard.press('ArrowDown');
  await expect(selected(page)).toContainText('ports');
  await page.keyboard.press('Enter');
  // Then the entry of a port, by name.
  await expect(rows(page).filter({ hasText: 'publish a port' })).toBeVisible();
});

test('moving onto an empty row opens nothing; the key asks', async ({ page }) => {
  await open(page);
  await draft(page, service('image = "nginx"|\n      '));
  await page.keyboard.press('ArrowDown');
  await expect(page.locator('.ed-ghost')).toBeVisible();
  await expect(list(page)).toHaveCount(0);
  await page.keyboard.press('Control+Space');
  await expect(rows(page).first()).toBeVisible();
});

test('a name from the file is offered inside its quotes', async ({ page }) => {
  await open(page);
  await draft(page, service('image = "nginx"\n    network {\n      service = |\n    }').replace('services {\n', 'services {\n  ["vpn"] { image = "vpn" }\n'));
  await page.keyboard.type('"');
  await expect(rows(page)).toHaveText([/vpn/]);
});

for (const [width, height] of [[1280, 800], [390, 844]]) {
  test(`a recipe is written from an empty page with completion, by keyboard (${width})`, async ({ page }) => {
    await page.setViewportSize({ width, height });
    await page.route('**/web/stacks/*/*/validate', route => route.fulfill({ json: { verdict: 'clean' } }));
    await open(page);
    await draft(page, '|');
    const key = name => page.keyboard.press(name);
    // Types the start of a row and takes it.
    const take = async (typed, row) => {
      if (typed) await page.keyboard.type(typed);
      else await expect(rows(page).first()).toBeVisible();
      if (!(await list(page).count())) await key('Control+Space');
      await expect(rows(page).filter({ hasText: row }).first()).toBeVisible();
      if (!(await selected(page).count())) await key('ArrowDown');
      while (!(await selected(page).innerText()).includes(row)) await key('ArrowDown');
      await key('Enter');
    };
    const newLine = async () => { await key('Escape'); await key('End'); await key('Enter'); };
    await key('Control+Space');
    await take('', 'Just the outline');
    // The name is selected first, then the cursor goes inside services.
    await page.keyboard.type('shop');
    await key('Tab');
    await key('Control+Space');
    await take('', 'a service');
    await page.keyboard.type('web');
    await key('Tab');
    await page.keyboard.type('nginx:alpine');
    await key('Tab');
    await take('por', 'ports');
    await take('', 'publish a port');
    // Through the two ports, which are right as they are.
    await page.keyboard.type('web');
    await key('Tab');
    await key('Tab');
    await key('End');
    await key('ArrowDown');
    await newLine();
    await take('env', 'environment');
    await take('', 'a variable');
    await page.keyboard.type('TOKEN');
    await key('Tab');
    // The value is a text: its words and then its quotes make room for a call.
    await key('Backspace');
    await key('Backspace');
    await page.keyboard.type('dill.');
    await take('req', 'required');
    await page.keyboard.type('TOKEN');
    await shot(page, `written-${width}`);
    const written = await text(page);
    expect(written).toContain('import "dill:helpers" as dill\n');
    expect(written).toContain('["web"] {\n    image = "nginx:alpine"');
    expect(written).toContain('["web"] { target = 80; published = 8080 }');
    expect(written).toContain('["TOKEN"] = dill.required("TOKEN")');
    await expect(problems(page)).toHaveCount(0);
    expect(await fits(page)).toBe(true);
  });
}

test('Insert block is a button beside Format, used with the keyboard alone', async ({ page }) => {
  await page.route('**/api/recipes/*', route => route.fulfill({ json: { body: '// fixture block' } }));
  await open(page);
  const button = page.getByRole('button', { name: 'Insert block' });
  await button.focus();
  await page.keyboard.press('Enter');
  const menu = page.getByRole('group', { name: 'Building blocks' });
  await expect(menu).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(menu).toBeHidden();
  await expect(button).toBeFocused();
  await page.keyboard.press('Enter');
  await shot(page, 'insert-block');
  await page.keyboard.press('ArrowDown');
  await page.keyboard.press('Enter');
  await expect(menu).toBeHidden();
  await expect(page.locator('.cm-content')).toContainText('// fixture block');
  await expect(page.locator('.cm-content')).toBeFocused();
});

for (const theme of ['dark', 'light']) {
  test(`on touch the list waits to be asked (${theme}, 390)`, async ({ browser }) => {
    const context = await browser.newContext({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true });
    await context.addInitScript(value => localStorage.setItem('theme', value), theme);
    const page = await context.newPage();
    await open(page);
    await draft(page, service('image = "nginx"|'));
    await page.keyboard.press('Enter');
    await expect(page.locator('.ed-ghost')).toContainText('ports, environment, mounts?');
    await expect(list(page)).toHaveCount(0);
    await expect(page.locator('.ed-ghost kbd')).toHaveCount(0);
    await shot(page, `touch-quiet-${theme}`);
    await page.getByRole('button', { name: 'Help' }).tap();
    await expect(page.getByRole('region', { name: 'Help' })).toContainText('No help here');
    await page.getByRole('button', { name: 'Help' }).tap();
    await page.getByRole('button', { name: 'Suggest' }).tap();
    await expect(rows(page).first()).toBeVisible();
    expect(await fits(page)).toBe(true);
    await shot(page, `touch-suggest-${theme}`);
    await rows(page).filter({ has: page.locator('.cm-completionLabel', { hasText: /^restart$/ }) }).tap();
    expect(await line(page)).toContain('restart = ');
    await context.close();
  });
}

test('help for the setting at the cursor, by key and by hover', async ({ page }) => {
  await open(page);
  await draft(page, service('image = "nginx"\n      restart = "al|ways"'));
  await page.keyboard.press('F1');
  const panel = page.getByRole('region', { name: 'Help' });
  await expect(panel).toContainText('restart');
  await expect(panel).toContainText('"unless-stopped"');
  await expect(panel).toContainText('Default "unless-stopped"');
  await expect(panel.getByRole('link', { name: 'Recipe reference' })).toHaveAttribute('href', /\/recipes\/fields\/#service$/);
  await shot(page, 'help-panel');
  await page.keyboard.press('Escape');
  await expect(panel).toBeHidden();
  const at = await page.evaluate(() => window._pklView.coordsAtPos(window._pklView.state.doc.toString().indexOf('image') + 2));
  await page.mouse.move(at.left, (at.top + at.bottom) / 2, { steps: 3 });
  await expect(page.locator('.cm-tooltip .ed-help')).toContainText('Image to run');
});

const BROKEN = `${HEAD}name = "media"
engine = "docker"
services {
  ["web"] {
    image = "nginx"
    restrat = "always"
    memLimit = 256
    mounts { ["/var/cache"] { volume = "cache" } }
    ports { ["web"] { target = 80; published = 8080 } }
  }
  ["admin"] {
    image = "adminer"
    ports { ["web"] { target = 8080; published = 8080 } }
  }
}
`;
// All of them, also those that wait behind the first.
const problems = page => page.locator('.ed-problems > li');

test('problems are underlined and listed, with fixes', async ({ page }) => {
  await open(page);
  await draft(page, BROKEN + '|');
  await expect(problems(page)).toHaveCount(4);
  await expect(page.getByRole('status').filter({ hasText: 'problems' })).toHaveText('4 problems');
  await expect(problems(page).nth(0)).toContainText('line 8');
  await expect(problems(page).nth(0)).toContainText('Did you mean restart?');
  await expect(page.locator('.cm-brine-problem')).toHaveCount(4);
  await expect(problems(page).nth(1)).toBeHidden();
  await page.getByRole('button', { name: '3 more' }).press('Enter');
  await expect(problems(page).nth(3)).toBeVisible();
  await shot(page, 'problems');
  await problems(page).nth(0).getByRole('button', { name: 'Change to restart' }).click();
  await problems(page).filter({ hasText: 'needs a unit' }).getByRole('button', { name: 'Add .mib' }).click();
  await problems(page).filter({ hasText: 'not declared' }).getByRole('button', { name: 'Declare cache' }).click();
  await problems(page).filter({ hasText: 'already used' }).getByRole('button', { name: 'Use 8081' }).click();
  await expect(problems(page)).toHaveCount(0);
  const fixed = await text(page);
  expect(fixed).toContain('volumes {\n  ["cache"] {}\n}');
  expect(fixed).toContain('published = 8081');
});

test('F8 moves between problems and the fix key mends, with the keyboard alone', async ({ page }) => {
  await open(page);
  await draft(page, '|' + BROKEN);
  await expect(problems(page)).toHaveCount(4);
  await page.keyboard.press('F8');
  expect(await line(page)).toContain('restrat');
  await page.keyboard.press('F8');
  expect(await line(page)).toContain('memLimit');
  await page.keyboard.press('Shift+F8');
  expect(await line(page)).toContain('restrat');
  await page.keyboard.press('ControlOrMeta+Period');
  expect(await line(page)).toContain('restart = "always"');
  await expect(problems(page)).toHaveCount(3);
});

test('nothing is marked on the row being typed', async ({ page }) => {
  await open(page);
  await draft(page, service('image = "nginx"\n      |'));
  await page.keyboard.type('memLimit = 256');
  await page.keyboard.press('Escape');
  await page.waitForTimeout(1500);
  await expect(problems(page)).toHaveCount(0);
  await page.keyboard.press('ArrowUp');
  await expect(problems(page)).toHaveCount(1);
});

test('an idle page runs no checks and asks the server for nothing', async ({ page }) => {
  await open(page);
  await expect(page.locator('.cm-content')).toBeVisible();
  await page.waitForTimeout(1500);
  const asked = [];
  page.on('request', request => asked.push(request.url()));
  await page.evaluate(() => {
    window.timers = [];
    const later = window.setTimeout;
    window.setTimeout = (...args) => { window.timers.push(`${args[1]} ${new Error().stack}`); return later(...args); };
  });
  await page.waitForTimeout(5000);
  // The shell's own attention badge keeps its timer; the editor keeps none.
  expect(await page.evaluate(() => window.timers.filter(t => t.includes('/vendor/editor.js')))).toEqual([]);
  expect(asked.filter(url => /\/(validate|check|schema)/.test(url))).toEqual([]);
});

test('390 px holds the list and the touch buttons', async ({ browser }) => {
  const context = await browser.newContext({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true });
  const page = await context.newPage();
  await open(page);
  await draft(page, '|' + BROKEN);
  await expect(problems(page)).toHaveCount(4);
  await problems(page).first().getByRole('button', { name: 'line 8' }).tap();
  expect(await line(page)).toContain('restrat');
  expect(await fits(page)).toBe(true);
  await problems(page).first().scrollIntoViewIfNeeded();
  await shot(page, 'problems-390');
  await context.close();
});

test('one schema serves every version of Dill\'s, and marks no name of another', async ({ page }) => {
  // The fixture's Dill check reports made-up problems for any draft the quick
  // checks pass. This test is about the quick checks, so Dill finds nothing, and
  // its line shows that they have run and left nothing.
  await page.route('**/web/stacks/*/*/validate', route => route.fulfill({ json: { verdict: 'clean' } }));
  await open(page);
  const clean = () => expect(page.locator('.ed-dill')).toHaveText('Checked by Dill: no problems.');
  const misspelt = service('image = "nginx"\n      restrat = "always"|');
  await draft(page, misspelt.replace('@0.32.0', '@0.23.0'));
  await expect(problems(page)).toHaveCount(1);
  await draft(page, misspelt.replace('pkg.ushd.ca', 'packages.example.test'));
  await clean();
  await expect(problems(page)).toHaveCount(0);
});

test('New stack has suggestions and quick checks in its Pkl files, and sends no check', async ({ page }) => {
  const posted = [];
  page.on('request', request => { if (request.method() === 'POST') posted.push(request.url()); });
  await page.goto(new URL('/stacks/new', base()).href);
  await page.getByRole('button', { name: 'Write Pkl' }).click();
  const editor = page.locator('.cm-content').first();
  await expect(editor).toBeVisible();
  await editor.click();
  await page.keyboard.press('ControlOrMeta+a');
  await page.keyboard.press('Backspace');
  await page.keyboard.insertText(service('image = "nginx"\n      restrat = "always"'));
  const found = page.locator('.nf-panel').first().locator('.ed-problems > li');
  await expect(found).toHaveCount(1);
  await found.getByRole('button', { name: /restart/ }).last().press('Enter');
  await expect(found).toHaveCount(0);
  await page.keyboard.press('Enter');
  await page.keyboard.type('mem');
  await expect(rows(page).first()).toContainText('memLimit');
  await page.keyboard.press('Escape');
  await shot(page, 'new-stack');

  // A file that is not Pkl has none of it.
  await page.getByRole('button', { name: 'Add file' }).click();
  await page.getByRole('textbox', { name: 'New filename' }).fill('nginx.conf');
  await page.keyboard.press('Enter');
  const added = page.locator('.nf-panel').nth(1);
  await expect(added.locator('.cm-content')).toBeVisible();
  await expect(added.locator('.ed-under')).toHaveCount(0);
  await page.waitForTimeout(1500);
  expect(posted).toEqual([]);
});

test('a block is inserted although the browser gives the clicked row no focus', async ({ page }) => {
  await page.route('**/api/recipes/*', route => route.fulfill({ json: { body: '// fixture block' } }));
  await open(page);
  await page.getByRole('button', { name: 'Insert block' }).click();
  // As Safari does on a click: focus moves to the page around the list.
  await page.evaluate(() => document.querySelector('main').focus());
  await page.getByRole('button', { name: 'Insert PostgreSQL Database at cursor' }).click();
  await expect(page.locator('.cm-content')).toContainText('// fixture block');
});
