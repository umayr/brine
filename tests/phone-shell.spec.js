const { test, expect } = require('@playwright/test');

// The phone's shell: its header, the bar at the thumb, the two sheets and the plan's bar. Every stack of this fixture
// deploys through an agent; answers to plans are scripted here and the page script is real.
const base = process.env.BRINE_LOCAL_DEPLOY_BASE_URL;
const signedIn = process.env.BRINE_UPDATE_BASE_URL;
test.skip(!base, 'Requires the local deploy fixture');
test.use({ viewport: { width: 390, height: 844 }, hasTouch: true });

const stack = () => new URL('/stacks/observability', base).href;
const bar = page => page.locator('.ui-bar:visible');
const words = locator => locator.evaluateAll(all => all.filter(el => el.getClientRects().length).map(el => el.querySelector('span')?.textContent.trim() || el.textContent.trim()));
const places = page => words(page.locator('.ui-bar-nav > *'));
const actions = page => words(page.locator('.ui-bar-actions > button'));
const more = page => page.locator('.ui-bar-actions .ui-bar-more');
const sheet = page => page.locator('#actions-sheet');
// A container read would put the fixture's own state back, so it is waited for.
const observe = async (page, total, up) => {
  await page.locator('#stack-containers [data-row]').first().waitFor({ state: 'attached' });
  await page.evaluate(([total, up]) => {
    const span = total === null ? '<span data-observed>state unknown</span>' : `<span data-observed data-total="${total}" data-up="${up}">x</span>`;
    document.getElementById('stack-state').innerHTML = span;
  }, [total, up]);
};

async function signIn(page, at = signedIn) {
  await page.goto(new URL('/login', at).href);
  await page.locator('#user').fill('admin');
  await page.locator('#password').fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL(url => url.pathname !== '/login');
}

const review = `<section class="stack-plan stack-host-review" data-host-review data-stack="observability" data-request="${'a'.repeat(32)}">
  <div class="stack-plan-head"><h2 class="ui-section-title" tabindex="-1" data-plan-heading>Plan</h2></div>
  <div style="height:1200px">changes</div>
  <form class="stack-host-apply" data-host-apply><input type="hidden" name="request" value="${'a'.repeat(32)}">
    <label>Type observability to confirm <input type="text" name="confirm"></label>
    <div class="ui-actions ui-bar ui-bar-apply" role="group" aria-label="Plan"><button type="submit" class="ui-button ui-button-primary" data-host-apply-button data-palette-action="Apply" data-key="a"><span>Apply to this machine</span></button><button type="button" class="ui-button ui-button-ghost">Discard</button></div>
  </form>
  <p data-host-refusal role="status" hidden></p><pre data-host-log hidden></pre><div data-host-final></div></section>`;

// Nothing of the page lies over the middle of the element.
const uncovered = locator => locator.evaluate(el => {
  const box = el.getBoundingClientRect();
  return el.contains(document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2)) && box.bottom <= innerHeight && box.top >= 0;
});

for (const [width, zoom] of [[390, 100], [360, 130]]) {
  test(`the header is one line and the places are on the bar at ${width}px with text at ${zoom}%`, async ({ page }) => {
    await page.setViewportSize({ width, height: 800 });
    await page.goto(new URL('/', base).href);
    await page.addStyleTag({ content: `html { font-size: ${zoom}% }` });
    await expect.poll(() => places(page)).toEqual(['Dashboard', 'Stacks', 'Containers', 'Hosts', 'More']);
    const header = await page.locator('.ui-shell').boundingBox();
    expect(header.height).toBeLessThanOrEqual(50 * zoom / 100);
    await expect(page.locator('.ui-shell-nav')).toBeHidden();
    await expect(page.locator('.ui-shell-search')).toBeInViewport({ ratio: 1 });
    await expect(page.locator('.ui-shell kbd')).toBeHidden();
    const boxes = await bar(page).locator('> *').evaluateAll(all => all.map(el => ({ top: el.getBoundingClientRect().top, cut: el.scrollWidth - el.clientWidth })));
    expect(new Set(boxes.map(box => box.top)).size).toBe(1);
    expect(Math.max(...boxes.map(box => box.cut))).toBeLessThanOrEqual(1);
    await expect(bar(page).locator('[aria-current="page"]')).toHaveText('Dashboard');
    expect(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)).toBeLessThanOrEqual(0);
  });
}

test('More opens a sheet with the other pages, by keyboard alone, and Escape gives the focus back', async ({ page }) => {
  await page.goto(new URL('/', base).href);
  const opener = bar(page).getByRole('button', { name: 'More' });
  await opener.focus();
  await page.keyboard.press('Enter');
  const dialog = page.getByRole('dialog', { name: 'More pages' });
  await expect(dialog.getByRole('link')).toHaveText(['Images', 'Settings', 'Building blocks', 'Repositories', 'Networks and volumes', 'Runs']);
  await expect(dialog.getByRole('button')).toHaveText(['Light or dark', 'Close']);
  const theme = await page.evaluate(() => document.documentElement.dataset.theme);
  await dialog.getByRole('button', { name: 'Light or dark' }).press('Enter');
  expect(await page.evaluate(() => document.documentElement.dataset.theme)).not.toBe(theme);
  await page.keyboard.press('Escape');
  await expect(dialog).toBeHidden();
  await expect(opener).toBeFocused();
  // A tap around the sheet closes it too.
  await opener.click();
  await page.mouse.click(200, 20);
  await expect(dialog).toBeHidden();
  await opener.click();
  await dialog.getByRole('link', { name: 'Images' }).click();
  await expect(page).toHaveURL(/\/images$/);
  await expect(bar(page).getByRole('button', { name: 'More' })).toHaveAttribute('aria-current', 'true');
});

test('signing out from the sheet carries the CSRF token', async ({ page }) => {
  test.skip(!signedIn, 'Requires the signed-in fixture');
  await signIn(page);
  await bar(page).getByRole('button', { name: 'More' }).click();
  const form = page.locator('#places-sheet form[action="/logout"]');
  expect(await form.locator('input[name="_csrf"]').inputValue()).toBe(await page.locator('meta[name="csrf-token"]').getAttribute('content'));
  await form.getByRole('button', { name: 'Sign out' }).click();
  await expect(page).toHaveURL(/\/login/);
});

test('a stack has its actions on the bar and the rest behind More, one set for both widths', async ({ page }) => {
  await page.goto(stack());
  await observe(page, 2, 2);
  await expect.poll(() => actions(page)).toEqual(['Plan', 'Update', 'Restart', 'Stop', 'More']);
  await expect(page.locator('.ui-bar-nav')).toBeHidden();
  await expect(page.locator('.ui-shell-back')).toHaveText('Stacks');
  await expect(page.locator('.ui-shell-brand')).toBeHidden();
  await expect(page.locator('.ui-crumbs')).toBeHidden();
  await expect(page.locator('.ui-bar kbd').first()).toBeHidden();
  for (const id of ['host-plan-button', 'host-start-button', 'host-down-button', 'stack-delete-button']) await expect(page.locator('#' + id)).toHaveCount(1);

  await more(page).click();
  await expect.poll(() => words(sheet(page).locator('[data-sheet-actions] > button'))).toEqual(['Start', 'Run job', 'Down', 'Teardown', 'Delete']);
  await expect(sheet(page).locator('#host-start-button .ui-action-does')).toHaveText('Off: Every container is already running.');
  await expect(sheet(page).locator('#host-down-button .ui-action-does')).toContainText('Keeps images, volumes, networks and files.');
  // The line stands between what runs and what removes.
  expect(await sheet(page).locator('[data-sheet-actions] > hr + button').getAttribute('id')).toBe('host-down-button');

  // Wide again, every button is back where it was.
  await page.setViewportSize({ width: 1440, height: 900 });
  await expect(sheet(page)).toBeHidden();
  await expect.poll(() => words(page.getByRole('group', { name: 'Stack actions' }).getByRole('button'))).toEqual(['Plan', 'Update', 'Restart', 'Stop', 'Start', 'Run job', 'Down', 'Teardown', 'Delete']);
  await expect(page.locator('.ui-action-does').first()).toBeHidden();
  await expect(page.locator('.ui-bar-nav')).toBeHidden();
});

test('Start takes the place of Stop only when nothing is known to run', async ({ page }) => {
  await page.goto(stack());
  await observe(page, 2, 0);
  await expect.poll(() => actions(page)).toEqual(['Plan', 'Update', 'Restart', 'Start', 'More']);
  await observe(page, null, null);
  await expect.poll(() => actions(page)).toEqual(['Plan', 'Update', 'Restart', 'Stop', 'More']);
});

test('an action that is off says why and sends nothing, on the bar and in the sheet', async ({ page }) => {
  let sent = 0;
  page.on('request', request => { if (request.url().includes('/host/plan')) sent++; });
  await page.goto(stack());
  await observe(page, 2, 2);
  await more(page).click();
  await sheet(page).locator('#host-start-button').click({ force: true });
  await expect(sheet(page)).toBeVisible();
  await page.keyboard.press('Escape');
  await observe(page, 0, 0);
  await bar(page).locator('#host-stop-button').click({ force: true });
  await expect(page.locator('#toasts')).toContainText('Nothing to stop: this stack has no containers.');
  expect(sent).toBe(0);
});

test('actions in the sheet keep their request, CSRF token and confirmation', async ({ page }) => {
  const plans = [];
  await page.route('**/web/stacks/observability/host/plan', route => {
    plans.push({ body: route.request().postData(), token: route.request().headers()['x-csrf-token'] });
    return route.fulfill({ body: review, contentType: 'text/html' });
  });
  test.skip(!signedIn, 'Requires the signed-in fixture');
  await signIn(page);
  const url = new URL('/stacks/observability', signedIn).href;
  await page.goto(url);
  const token = await page.locator('meta[name="csrf-token"]').getAttribute('content');
  expect(token).toBeTruthy();
  await more(page).click();
  await sheet(page).locator('#host-down-button').click();
  await expect(sheet(page)).toBeHidden();
  await expect(page.getByRole('tab', { name: 'Plan' })).toHaveAttribute('aria-selected', 'true');
  expect(plans).toEqual([{ body: 'action=down', token }]);

  await page.locator('.ui-bar-apply button', { hasText: 'Discard' }).waitFor();
  await page.goto(url);
  // By keyboard, so that where the focus goes back to is the browser's to keep.
  await more(page).focus();
  await page.keyboard.press('Enter');
  await sheet(page).locator('#stack-delete-button').press('Enter');
  await expect(sheet(page)).toBeHidden();
  await expect(page.locator('#confirm-modal')).toBeVisible();
  await expect(page.locator('#modal-name')).toBeFocused();
  await page.locator('#confirm-modal').getByRole('button', { name: 'Cancel' }).click();
  await expect(more(page)).toBeFocused();
});

for (const [label, size] of [['upright', { width: 390, height: 844 }], ['on its side', { width: 667, height: 375 }]]) {
  test(`a plan's bar is Apply and Discard, never covering the plan's end, ${label}`, async ({ page }) => {
    await page.setViewportSize(size);
    await page.route('**/web/stacks/observability/host/plan', route => route.fulfill({ body: review, contentType: 'text/html' }));
    await page.goto(stack());
    await page.locator('#host-plan-button').click();
    const apply = page.locator('[data-host-apply-button]');
    await expect(apply).toBeVisible();
    await expect(page.locator('[data-plan-heading]')).toBeFocused();
    await expect(page.locator('.ui-bar-actions')).toBeHidden();
    await expect(page.locator('.ui-bar-nav')).toBeHidden();
    await expect(page.locator('#plan-tools')).toBeHidden();
    expect(await uncovered(apply)).toBe(true);
    // The last field of the review can be scrolled clear of the bar.
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    const field = page.getByRole('textbox', { name: 'Type observability to confirm' });
    expect(await uncovered(field)).toBe(true);
    // Another tab has the stack's actions again.
    await page.getByRole('tab', { name: 'Compose' }).click();
    await expect.poll(() => actions(page)).toContain('Plan');
    await expect(apply).toBeHidden();
  });
}

test('the on-screen keyboard leaves the bar and the field being typed in both in sight', async ({ page }) => {
  await page.route('**/web/stacks/observability/host/plan', route => route.fulfill({ body: review, contentType: 'text/html' }));
  await page.goto(stack());
  await page.locator('#host-plan-button').click();
  const field = page.getByRole('textbox', { name: 'Type observability to confirm' });
  await field.focus();
  // As a keyboard that covers the page without resizing it does.
  await page.evaluate(() => {
    Object.defineProperty(window.visualViewport, 'height', { configurable: true, get: () => innerHeight - 320 });
    window.visualViewport.dispatchEvent(new Event('resize'));
  });
  const apply = page.locator('[data-host-apply-button]');
  await expect.poll(async () => (await apply.boundingBox()).y + (await apply.boundingBox()).height).toBeLessThanOrEqual(844 - 320);
  await expect.poll(async () => (await field.boundingBox()).y + (await field.boundingBox()).height).toBeLessThanOrEqual((await page.locator('.ui-bar-apply').boundingBox()).y);
});

test('a applies a plan by keyboard', async ({ page }) => {
  let applied = 0;
  await page.route('**/web/stacks/observability/host/plan', route => route.fulfill({ body: review, contentType: 'text/html' }));
  await page.route('**/web/stacks/observability/host/apply', route => { applied++; return route.fulfill({ body: 'Refused for the test' }); });
  await page.goto(stack());
  await page.locator('#host-plan-button').click();
  await expect(page.locator('[data-plan-heading]')).toBeFocused();
  await page.keyboard.press('a');
  await expect(page.locator('[data-host-refusal]')).toHaveText('Refused for the test');
  expect(applied).toBe(1);
});

test('a container and a host have a way back in the header', async ({ page }) => {
  await page.goto(new URL('/containers', base).href);
  const rows = page.locator('#containers-body [data-inventory-row]');
  await expect(rows.first()).toBeAttached();
  const group = page.locator('#containers-body [data-ctr-open]').first();
  if (await group.getAttribute('aria-expanded') !== 'true') await group.click();
  await rows.first().locator('.ui-opens-row').click();
  await rows.first().locator('dd a').click();
  await expect(page.locator('.ui-shell-back')).toHaveText('Containers');
  await page.locator('.ui-shell-back').click();
  await expect(page).toHaveURL(/\/containers$/);
  const hosts = process.env.BRINE_HOSTS_HISTORY_BASE_URL;
  test.skip(!hosts, 'Requires the hosts fixture');
  await signIn(page, hosts);
  await page.goto(new URL('/hosts/local', hosts).href);
  await expect(page.locator('.ui-shell-back')).toHaveText('Hosts');
});
