const fs = require('fs');
const { test, expect } = require('@playwright/test');

const base = () => process.env.BRINE_FIXTURE_BASE_URL;
const shots = process.env.BRINE_SHOT_DIR;
const GOOD = 'amends "package://pkg.ushd.ca/dill@0.32.0#/dill.pkl"\n\nconfig {\n  name = "homepage"\n  engine = "docker"\n  services {\n    ["web"] {\n      image = "nginx:alpine"\n    }\n  }\n}\n';

// The checks the page sends; answer stands in for the server when given.
async function open(page, answer, path = '/stacks/homepage/edit') {
  const sent = [];
  await page.route('**/web/stacks/*/validate', async route => {
    const body = new URLSearchParams(route.request().postData() || '');
    if (body.get('live') !== '1') return route.continue();
    sent.push({ body, csrf: route.request().headers()['x-csrf-token'] });
    if (!answer) return route.continue();
    const reply = await answer(sent.length);
    await route.fulfill(typeof reply === 'string' ? { status: 500, body: reply } : { json: reply }).catch(() => {});
  });
  await page.goto(new URL(path, base()).href);
  await expect(page.locator('.cm-content').first()).toBeVisible();
  return sent;
}

const write = (page, text) => page.evaluate(value => {
  const view = window._pklView;
  view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: value } });
}, text);

const said = page => page.locator('.ed-dill');
const problems = page => page.getByRole('list', { name: 'Problems' }).locator('li');
const shot = async (page, name) => {
  if (!shots) return;
  fs.mkdirSync(shots, { recursive: true });
  await page.screenshot({ path: `${shots}/${name}.png`, fullPage: true });
};

test('opening sends nothing; an edit is checked after a pause', async ({ page }) => {
  const sent = await open(page, () => ({ verdict: 'clean', took: 40 }));
  await page.waitForTimeout(2000);
  expect(sent).toHaveLength(0);
  await write(page, GOOD);
  await expect(said(page)).toHaveText('Checked by Dill: no problems.');
  expect(sent).toHaveLength(1);
  expect(sent[0].body.get('pkl_content')).toBe(GOOD);
  expect(sent[0].body.get('active_file')).toBe('compose.pkl');
  await shot(page, 'checked');
  // Nothing more while the page is idle.
  await page.waitForTimeout(3000);
  expect(sent).toHaveLength(1);
});

test('typing on stops the check and only the newest text is answered', async ({ page }) => {
  let release;
  const held = new Promise(resolve => { release = resolve; });
  const sent = await open(page, async count => {
    if (count > 1) return { verdict: 'clean' };
    await held;
    return { verdict: 'invalid', problems: [{ line: 8, message: 'An answer about old text.' }] };
  });
  await write(page, GOOD);
  await expect(page.locator('.ed-checking')).toBeVisible();
  await shot(page, 'checking');
  await write(page, GOOD.replace('alpine', 'latest'));
  release();
  await expect(said(page)).toHaveText('Checked by Dill: no problems.');
  expect(sent).toHaveLength(2);
  await expect(problems(page)).toHaveCount(0);
});

test('a problem on the line being written is named, and marked on leaving it', async ({ page }) => {
  const sent = await open(page, () => ({ verdict: 'clean' }));
  await write(page, GOOD);
  await expect(said(page)).toHaveText('Checked by Dill: no problems.');
  await page.evaluate(() => {
    const view = window._pklView, at = view.state.doc.line(8).to;
    view.dispatch({ selection: { anchor: at } });
    view.focus();
  });
  await page.keyboard.press('Enter');
  await page.keyboard.type('restart = "sometimes"');
  await expect(said(page)).toHaveText('Line 9 has a problem. It is marked when you leave the line.');
  await expect(problems(page)).toHaveCount(0);
  await page.keyboard.press('Escape');
  await page.keyboard.press('ArrowUp');
  await expect(problems(page)).toHaveCount(1);
  await expect(said(page)).toHaveText('Dill checks when these are fixed.');
  expect(sent).toHaveLength(1);
});

test('Dill waits for the quick checks, and its problems join the same list', async ({ page }) => {
  // The fixture's stand-in for Pkl answers this one.
  const sent = await open(page);
  await write(page, GOOD.replace('image =', 'imgae ='));
  await expect(said(page)).toHaveText('Dill checks when these are fixed.');
  expect(sent).toHaveLength(0);
  await write(page, GOOD);
  await expect(said(page)).toHaveText('Checked by Dill.');
  await expect(problems(page).filter({ hasText: 'line 5' })).toContainText('Type mismatch');
  await expect(problems(page).filter({ hasText: 'modules/shared.pkl:2' })).toHaveCount(1);
  expect(await page.evaluate(() => window.injected)).toBeUndefined();
  expect(sent).toHaveLength(1);
  await shot(page, 'dill-problem');
});

test('a check that could not run is never no problems', async ({ page }) => {
  const replies = [{ verdict: 'unchecked', message: 'Dill did not answer within 5s.' }, 'broken', { verdict: 'network' }];
  await open(page, count => replies[count - 1] || { verdict: 'clean' });
  await write(page, GOOD);
  await expect(said(page)).toContainText('could not run. Dill did not answer within 5s.');
  await shot(page, 'could-not-check');
  await said(page).getByRole('button', { name: 'Try again' }).press('Enter');
  await expect(said(page)).toContainText('could not run. The request failed.');
  await said(page).getByRole('button', { name: 'Try again' }).click();
  await expect(said(page)).toContainText('Press Validate');
  await expect(said(page)).not.toContainText('no problems');
  await shot(page, 'needs-validate');
});

test('a slow check stops running by itself', async ({ page }) => {
  const sent = await open(page, () => ({ verdict: 'clean', took: 2600 }));
  await write(page, GOOD);
  await expect(said(page)).toContainText('no longer runs as you type');
  await write(page, GOOD.replace('alpine', 'latest'));
  await page.waitForTimeout(2000);
  expect(sent).toHaveLength(1);
  await expect(said(page)).toHaveText('Dill no longer checks this file as you type: press Validate.');
});

test('Validate takes over from a check that is waiting, and other files are not checked', async ({ page }) => {
  const sent = await open(page, () => ({ verdict: 'clean' }));
  await write(page, GOOD);
  await page.getByRole('button', { name: 'Validate', exact: true }).click();
  await expect(page.locator('#edit-result')).toContainText('Draft validation failed');
  await page.waitForTimeout(1500);
  expect(sent).toHaveLength(0);

  await open(page, undefined, '/stacks/observability/edit?file=' + encodeURIComponent('modules/settings & local.pkl'));
  const other = [];
  page.on('request', request => { if (request.method() === 'POST') other.push(request.url()); });
  await page.locator('.cm-content').click();
  await page.keyboard.type('x = 1');
  await page.waitForTimeout(2000);
  expect(other).toEqual([]);
});

// With sign-in on, the check carries the CSRF token and is answered.
test('a signed-in edit is checked', async ({ page }) => {
  const auth = process.env.BRINE_VISUAL_BASE_URL, password = process.env.BRINE_VISUAL_PASSWORD;
  test.skip(!auth || !password, 'Sign-in fixture required');
  await page.request.post(new URL('/login', auth).href, { form: { user: 'admin', password } });
  const sent = await open(page, undefined, new URL('/stacks/homepage/edit', auth).href);
  await write(page, GOOD);
  await expect(said(page)).toHaveText('Checked by Dill.');
  expect(sent).toHaveLength(1);
  expect(sent[0].csrf).toBeTruthy();
});
