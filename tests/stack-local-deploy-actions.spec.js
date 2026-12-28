const { test, expect } = require('@playwright/test');
const parts = require('./host-parts');
const { apiStackPath, stackPath, webStackPath } = require('./helpers/stack.cjs');

// Stacks on this machine deploy through Brine's own agent here, so the page has
// the agent's Plan and no Deploy button.
const base = process.env.BRINE_LOCAL_DEPLOY_BASE_URL;

// The delete question: type the name, then press its button.
async function typeName(page, name) {
  const dialog = page.locator('#confirm-modal');
  await dialog.getByRole('textbox').fill(name);
  await dialog.locator('#modal-confirm-btn').click();
}

test('with local deploys on, Delete sends the typed name and leaves the page', async ({ page }) => {
  const errors = [];
  page.on('pageerror', err => errors.push(err.message));
  let posts = 0, release;
  const held = new Promise(resolve => { release = resolve; });
  await page.route(`**${apiStackPath('observability')}`, async route => {
    expect(route.request().method()).toBe('DELETE');
    expect(route.request().postDataJSON()).toEqual({ remove_containers: true, confirm: 'observability' });
    posts++;
    await held;
    return route.fulfill({ status: 204 });
  });
  await page.goto(new URL(stackPath('observability'), base).href);
  await expect(page.locator('#deploy-button')).toHaveCount(0);
  const plan = page.locator('#host-plan-button');
  await expect(plan).toBeVisible();
  const remove = page.getByRole('button', { name: 'Delete', exact: true });

  await remove.click();
  await typeName(page, 'not-the-stack');
  await expect(page.getByText('That is not the stack name. Nothing was changed.')).toBeVisible();
  expect(posts).toBe(0);

  await typeName(page, 'observability');
  const status = page.locator('#stack-delete-result');
  await expect(status).toHaveText('Deleting stack…');
  // Every stack action is held while the delete runs, the agent's Plan too.
  await expect(remove).toBeDisabled();
  await expect(plan).toBeDisabled();
  release();
  await expect(page).toHaveURL(new URL('/stacks', base).href);
  expect(posts).toBe(1);
  expect(errors).toEqual([]);
});

test('with local deploys on, Git push runs and lets the stack actions go', async ({ page }) => {
  const errors = [];
  page.on('pageerror', err => errors.push(err.message));
  let posts = 0;
  await page.route(`**${apiStackPath('repo')}/git/push`, route => {
    if (route.request().method() === 'GET') return route.continue();
    expect(route.request().postDataJSON()).toEqual({ token: expect.any(String), message: 'Synthetic commit' });
    posts++;
    return route.fulfill({ contentType: 'text/plain', body: '[brine:done] git push complete\n' });
  });
  await page.goto(new URL(stackPath('repo'), base).href);
  await expect(page.locator('#deploy-button')).toHaveCount(0);
  await page.getByRole('button', { name: 'Push', exact: true }).click();
  const dialog = page.getByRole('dialog', { name: 'Push' });
  await dialog.getByRole('textbox', { name: 'Commit message' }).fill('Synthetic commit');
  await dialog.getByRole('button', { name: 'Push', exact: true }).click();
  await expect(page.locator('#action-status')).toHaveText('complete');
  // Released afterwards: Delete and the agent's Plan can be used again.
  await expect(page.getByRole('button', { name: 'Delete', exact: true })).toBeEnabled();
  await expect(page.locator('#host-plan-button')).toBeEnabled();
  expect(posts).toBe(1);
  expect(errors).toEqual([]);
});

test('at 390 px, the last auto-deploy keeps a compact state beside its commit', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(new URL(stackPath('auto'), base).href);
  const last = page.locator('#git-auto-deploy-last');
  await expect(last).toContainText('Refused');
  await expect(last).toContainText('96ef05b');
  await expect(last).toContainText('plan_refused');
  const row = await last.locator('.git-auto-last').boundingBox();
  const badge = await last.locator('.ui-state').boundingBox();
  expect(badge.width).toBeLessThan(row.width / 2);
  const commit = await last.getByText('96ef05b').boundingBox();
  expect(Math.abs(commit.y - badge.y)).toBeLessThan(badge.height);
  await last.screenshot({ path: test.info().outputPath('last-auto-deploy-390.png') });
});

test('at 390 px, the auto-deploy switch names the commit that turning it on deploys', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(new URL(stackPath('repo'), base).href);
  const next = page.locator('#git-auto-deploy-next');
  await page.locator('details', { has: next }).last().evaluate(node => { node.open = true; });
  await expect(next).toContainText(/Turning it on deploys the branch's newest commit\. At the last pull that was [0-9a-f]{7,}\./);
  await next.locator('xpath=..').screenshot({ path: test.info().outputPath('auto-deploy-switch-390.png') });
});

for (const theme of ['light', 'dark']) {
  test(`at 390 px in the ${theme} theme, the Plan tab it opens is fully in view`, async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await page.emulateMedia({ colorScheme: theme });
    await page.goto(new URL(stackPath('observability'), base).href);
    await page.locator('#host-plan-button').click();
    const tab = page.locator('#tab-Plan');
    await expect(tab).toHaveAttribute('aria-selected', 'true');
    const strip = await page.locator('.ui-tabs[role="tablist"]').boundingBox();
    const box = await tab.boundingBox();
    expect(box.x).toBeGreaterThanOrEqual(strip.x - 0.5);
    expect(box.x + box.width).toBeLessThanOrEqual(strip.x + strip.width + 0.5);
    await page.locator('.ui-tabs[role="tablist"]').screenshot({ path: test.info().outputPath(`plan-tab-${theme}.png`) });
  });
}

for (const [name, answer, words, why, signIn] of [
  ['Brine cannot be reached', route => route.abort(), 'Connection lost, checking', 'never sent again', null],
  ['Brine answers 503', route => route.fulfill({ status: 503, body: 'stopping' }), 'Connection lost, checking', 'never sent again', null],
  ['the session has expired', route => route.fulfill({ status: 401, body: 'Unauthorized' }), 'Signed out', 'Sign in to see how it ended', '/login?next=%2Fstacks%2Flocal%2Fobservability'],
  ['Brine answers another 4xx', route => route.fulfill({ status: 404, contentType: 'text/plain', body: 'Request not found\n' }), 'Outcome unknown', 'Request not found', null],
]) {
  test(`when ${name} after an apply is sent, the page says so and never shows success`, async ({ page }) => {
    await page.route(`**${webStackPath('observability')}/host/apply`, route => route.fulfill(parts.sent));
    await page.route(`**${webStackPath('observability')}/host/status**`, answer);
    await page.route(`**${webStackPath('observability')}/host/plan`, route => route.fulfill({ contentType: 'text/html', body: parts.review('observability') }));
    await page.goto(new URL(stackPath('observability'), base).href);
    await page.locator('#host-plan-button').click();
    await page.locator('[data-host-apply-button]').click();
    const line = parts.line(page);
    await expect(line.locator('[data-host-outcome]')).toHaveText(words);
    await expect(line).toHaveAttribute('data-level', 'unknown');
    await line.getByRole('button').first().click();
    await expect(line.locator('[data-host-why]')).toContainText(why);
    if (signIn) await expect(line.getByRole('link', { name: 'Sign in' })).toHaveAttribute('href', signIn);
    else await expect(line.getByRole('link')).toHaveCount(0);
  });
}

for (const [name, answer, want] of [
  ['cannot reach Brine', route => route.abort(), 'Plan unavailable: Brine could not be reached or failed to answer. Nothing was planned; try again.'],
  ['gets a 500', route => route.fulfill({ status: 500, body: 'internal detail' }), 'Plan unavailable: Brine could not be reached or failed to answer. Nothing was planned; try again.'],
  ['finds the session expired', route => route.fulfill({ status: 401, body: 'Unauthorized' }), 'Your session may have expired. Sign in again and plan again. Nothing was sent.'],
  ['gets another 4xx', route => route.fulfill({ status: 404, contentType: 'text/plain', body: 'stack not found\n' }), 'stack not found Nothing was planned.'],
]) {
  test(`a Plan that ${name} replaces the spinner with why`, async ({ page }) => {
    await page.route(`**${webStackPath('observability')}/host/plan`, answer);
    await page.goto(new URL(stackPath('observability'), base).href);
    await page.locator('#host-plan-button').click();
    const result = page.locator('#plan-result');
    await expect(result.locator('[data-host-plan-failed]')).toHaveText(want);
    await expect(result).not.toContainText('Planning');
    await expect(result).not.toContainText('internal detail');
    await expect(page.locator('#host-plan-button')).toBeEnabled();
  });
}

test('each request of a stack page says which stack it shows, and a refusal for another is read out', async ({ page }) => {
  const refusal = 'This page shows another stack now. Reload it.';
  await page.goto(new URL(stackPath('observability'), base).href);
  const shown = await page.locator('meta[name="brine-stack"]').getAttribute('content');
  expect(shown).toMatch(/^\S+\/observability \S+$/);
  const said = [];
  const refuse = (contentType, body) => route => {
    said.push(route.request().headers()['x-brine-stack']);
    return route.fulfill({ status: 409, contentType, body });
  };
  await page.route(`**${webStackPath('observability')}/host/plan`, refuse('text/plain', refusal));
  await page.route(`**${apiStackPath('observability')}`, refuse('application/json', JSON.stringify({ error: refusal, code: 'not_deleted' })));
  await page.locator('#host-plan-button').click();
  await expect(page.locator('[data-toast]')).toContainText(refusal);
  await page.getByRole('button', { name: 'Delete', exact: true }).click();
  await typeName(page, 'observability');
  await expect(page.locator('#stack-delete-result')).toHaveText(refusal);
  // A fetch of the page's own, and a plain form.
  await page.route('**/said', refuse('text/plain', ''));
  await page.evaluate(() => fetch('/said'));
  expect(said).toEqual([shown, shown, shown]);
  await page.locator('body').evaluate(body => {
    body.insertAdjacentHTML('beforeend', '<form method="post" action="/said"></form>');
    body.lastElementChild.addEventListener('submit', event => event.preventDefault());
    body.lastElementChild.requestSubmit();
  });
  expect(await page.locator('form[action="/said"] input[name="_stack"]').inputValue()).toBe(shown);
});
