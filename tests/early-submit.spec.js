const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

// A form that htmx sends, submitted before htmx has taken it, still goes through
// htmx: its fields never reach the page address.
const recipes = process.env.BRINE_RECIPES_BASE_URL;
const bring = process.env.BRINE_BRING_BASE_URL;

function watch(page) {
  const seen = { posts: [], pages: [] };
  page.on('request', r => {
    const url = new URL(r.url());
    if (r.method() !== 'GET') seen.posts.push(`${r.method()} ${url.pathname}`);
    if (r.isNavigationRequest()) seen.pages.push(url.pathname + url.search);
  });
  return seen;
}

// Presses the button as soon as it is on the page, twice.
const pressEarly = page => page.evaluate(() => document.addEventListener('htmx:afterSwap', event => {
  const button = event.target.querySelector('[data-create-submit]');
  if (!button || window.pressed) return;
  window.pressed = true;
  button.click();
  button.click();
}));

test('the recipe of a Compose file', async ({ page }) => {
  const seen = watch(page);
  await page.goto(new URL('/stacks/new', recipes).href);
  await page.getByRole('button', { name: 'Paste Compose' }).click();
  const form = page.locator('#compose-source');
  await form.getByLabel('Name', { exact: true }).fill('early-compose');
  await form.getByRole('textbox', { name: 'Compose file' }).fill('services:\n  web:\n    image: example/web:1\n');
  await form.getByRole('radio', { name: 'No, it is new' }).check();
  await pressEarly(page);
  await form.getByRole('button', { name: 'Convert' }).click();
  await expect(page).toHaveURL(/\/stacks\/local\/early-compose\?secret=api-token$/);
  expect(seen.posts.filter(p => p === 'POST /web/stacks')).toHaveLength(1);
  expect(seen.pages).toEqual(['/stacks/new', `${stackPath('early-compose')}?secret=api-token`]);
});

test('the recipe of a running app', async ({ page }) => {
  const seen = watch(page);
  // Part of the app: bring-app shares this fixture and needs the rest offered.
  await page.goto(new URL('/stacks/new?host=local&project=shop', bring).href);
  await expect(page.locator('[data-create-submit]:visible')).toBeVisible();
  await page.locator('#bring-result').getByRole('checkbox', { name: 'web' }).click();
  await expect(page.locator('#bring-result')).toContainText('outside this stack by web');
  await page.getByRole('textbox', { name: 'Stack name' }).fill('early-shop');
  await pressEarly(page);
  await page.locator('#bring-refresh').click();
  await expect(page).toHaveURL(/\/stacks\/local\/early-shop\?brought=shop&service=db&service=worker$/);
  expect(seen.posts.filter(p => p === 'POST /web/compose/running/stacks')).toHaveLength(1);
  expect(seen.pages).toEqual(['/stacks/new?host=local&project=shop', `${stackPath('early-shop')}?brought=shop&service=db&service=worker`]);
});

test('a page that is still loading', async ({ page }) => {
  const seen = watch(page);
  let load;
  const loaded = new Promise(resolve => { load = resolve; });
  await page.route('**/static/vendor/app.js*', async route => { await loaded; await route.continue(); });
  await page.goto(new URL('/stacks/new?host=local&project=shop', bring).href, { waitUntil: 'commit' });
  await page.getByRole('textbox', { name: 'Stack name' }).fill('still-loading');
  await page.locator('#bring-refresh').click({ noWaitAfter: true });
  expect(seen.posts).toEqual([]);
  load();
  await expect(page.getByRole('textbox', { name: 'Contents of compose.pkl' })).toContainText('name = "still-loading"');
  expect(seen.pages).toEqual(['/stacks/new?host=local&project=shop']);
});

test('any verb, with the button that was pressed', async ({ page }) => {
  await page.goto(new URL('/stacks/new', recipes).href);
  const seen = watch(page);
  const bodies = [];
  await page.route('**/early/*', route => { bodies.push(route.request().postData() ?? new URL(route.request().url()).search); return route.fulfill({ contentType: 'text/html', body: '' }); });
  for (const verb of ['put', 'patch', 'delete']) {
    await page.evaluate(verb => {
      document.querySelector('main').insertAdjacentHTML('beforeend',
        `<form hx-${verb}="/early/${verb}" hx-swap="none"><input type="hidden" name="field" value="${verb}"><button name="go" value="yes">Send ${verb}</button></form>`);
    }, verb);
    await page.getByRole('button', { name: `Send ${verb}` }).click();
    await expect.poll(() => bodies.at(-1)).toContain(`field=${verb}&go=yes`);
  }
  expect(seen.posts).toEqual(['PUT /early/put', 'PATCH /early/patch', 'DELETE /early/delete']);
  expect(seen.pages).toEqual([]);
});
