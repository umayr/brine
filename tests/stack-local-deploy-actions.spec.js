const { test, expect } = require('@playwright/test');
// Stacks on this machine deploy through Brine's own agent here, so the page has
// the agent's Plan and no Deploy button.
const base = process.env.BRINE_LOCAL_DEPLOY_BASE_URL;

test('with local deploys on, Delete sends the typed name and leaves the page', async ({ page }) => {
  const errors = [];
  page.on('pageerror', err => errors.push(err.message));
  let posts = 0, release;
  const held = new Promise(resolve => { release = resolve; });
  await page.route('**/api/stacks/observability', async route => {
    expect(route.request().method()).toBe('DELETE');
    expect(route.request().postDataJSON()).toEqual({ remove_containers: true, confirm: 'observability' });
    posts++;
    await held;
    return route.fulfill({ status: 204 });
  });
  await page.goto(new URL('/stacks/observability', base).href);
  await expect(page.locator('#deploy-button')).toHaveCount(0);
  const plan = page.locator('#host-plan-button');
  await expect(plan).toBeVisible();
  const remove = page.getByRole('button', { name: 'Delete', exact: true });

  page.once('dialog', dialog => dialog.accept('not-the-stack'));
  await remove.click();
  await expect(page.getByText('Confirmation did not match the stack name')).toBeVisible();
  expect(posts).toBe(0);

  page.once('dialog', dialog => dialog.accept('observability'));
  await remove.click();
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
  await page.route('**/api/stacks/repo/git/push', route => {
    expect(route.request().method()).toBe('POST');
    expect(route.request().postDataJSON()).toEqual({ message: 'Synthetic commit' });
    posts++;
    return route.fulfill({ contentType: 'text/plain', body: '[brine:done] git push complete\n' });
  });
  await page.goto(new URL('/stacks/repo', base).href);
  await expect(page.locator('#deploy-button')).toHaveCount(0);
  await page.getByRole('button', { name: 'Push staged changes', exact: true }).click();
  const dialog = page.getByRole('dialog', { name: 'Push changes' });
  await dialog.getByRole('textbox', { name: 'Commit message' }).fill('Synthetic commit');
  await dialog.getByRole('button', { name: 'Push', exact: true }).click();
  await expect(page.locator('#action-status')).toHaveText('complete');
  // Released afterwards: Delete and the agent's Plan can be used again.
  await expect(page.getByRole('button', { name: 'Delete', exact: true })).toBeEnabled();
  await expect(page.locator('#host-plan-button')).toBeEnabled();
  expect(posts).toBe(1);
  expect(errors).toEqual([]);
});

test('at 390 px, the last auto-deploy keeps a compact badge beside its commit', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(new URL('/stacks/auto', base).href);
  const last = page.locator('#git-auto-deploy-last');
  await expect(last).toContainText('Refused');
  await expect(last).toContainText('96ef05b');
  await expect(last).toContainText('plan_refused');
  const row = await last.locator('.git-auto-last').boundingBox();
  const badge = await last.locator('.ui-badge').boundingBox();
  expect(badge.width).toBeLessThan(row.width / 2);
  const commit = await last.getByText('96ef05b').boundingBox();
  expect(Math.abs(commit.y - badge.y)).toBeLessThan(badge.height);
  await last.screenshot({ path: test.info().outputPath('last-auto-deploy-390.png') });
});

for (const theme of ['light', 'dark']) {
  test(`at 390 px in the ${theme} theme, the stack list and page list what Brine's own agent refuses, with the fix`, async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await page.emulateMedia({ colorScheme: theme });
    await page.goto(new URL('/stacks', base).href);
    const note = page.locator('#local-agent-inventory');
    await expect(note).toContainText("Local stacks deploy through Brine's own agent");
    await expect(note.locator('[data-inventory-stack="auto"]')).toContainText('Move the file it reads');
    const box = await note.boundingBox();
    expect(box.x + box.width).toBeLessThanOrEqual(390);
    await note.screenshot({ path: test.info().outputPath(`inventory-list-${theme}.png`) });

    await note.getByRole('link', { name: 'auto' }).click();
    const own = page.locator('#local-agent-inventory');
    await expect(own).toContainText('its recipe reads outside its folder');
    await expect(page.locator('#host-plan-button')).toBeVisible();
    const ownBox = await own.boundingBox();
    expect(ownBox.x + ownBox.width).toBeLessThanOrEqual(390);
    await own.screenshot({ path: test.info().outputPath(`inventory-page-${theme}.png`) });
  });
}

for (const theme of ['light', 'dark']) {
  test(`at 390 px in the ${theme} theme, the Plan tab it opens is fully in view`, async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await page.emulateMedia({ colorScheme: theme });
    await page.goto(new URL('/stacks/observability', base).href);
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

for (const [name, answer, want, link] of [
  ['Brine cannot be reached', route => route.abort(), 'Lost connection to Brine; the deploy may still be finishing. Reload to see its result.', ['Reload to see its result', '/stacks/observability?tab=history']],
  ['Brine answers 503', route => route.fulfill({ status: 503, body: 'stopping' }), 'Lost connection to Brine; the deploy may still be finishing. Reload to see its result.', ['Reload to see its result', '/stacks/observability?tab=history']],
  ['the session has expired', route => route.fulfill({ status: 401, body: 'Unauthorized' }), "Your session may have expired. Sign in again to see the deploy's result.", ['Sign in again', '/login?next=%2Fstacks%2Fobservability%3Ftab%3Dhistory']],
  ['Brine answers another 4xx', route => route.fulfill({ status: 404, contentType: 'text/plain', body: 'Request not found\n' }), 'Request not found', null],
]) {
  test(`when ${name} after an apply is sent, the page says so and never shows success`, async ({ page }) => {
    await page.route('**/web/stacks/observability/host/apply', route => route.fulfill({
      status: 200, headers: { 'Content-Type': 'text/plain', 'X-Brine-Host-Apply': 'sent' }, body: 'applying…\n',
    }));
    await page.route('**/web/stacks/observability/host/status**', answer);
    // A review with the hooks of partials/host-review.html.
    await page.route('**/web/stacks/observability/host/plan', route => route.fulfill({
      status: 200, contentType: 'text/html', body: `<section class="stack-plan ui-panel stack-host-review" data-host-review data-stack="observability" data-request="r-1">
        <form class="stack-host-apply" data-host-apply onsubmit="return hostApply(event, this)"><button type="submit" data-host-apply-button>Apply to this machine</button></form>
        <p data-host-refusal role="status" hidden></p><pre data-host-log hidden></pre><div data-host-final></div></section>`,
    }));
    await page.goto(new URL('/stacks/observability', base).href);
    await page.locator('#host-plan-button').click();
    const review = page.locator('[data-host-review]');
    await review.locator('[data-host-apply-button]').click();
    const note = review.locator('[data-host-lost]');
    await expect(note).toHaveText(want);
    if (link) await expect(note.getByRole('link', { name: link[0] })).toHaveAttribute('href', link[1]);
    else await expect(note.getByRole('link')).toHaveCount(0);
    await expect(review).not.toContainText('Succeeded');
  });
}

for (const [name, answer, want] of [
  ['cannot reach Brine', route => route.abort(), 'Plan unavailable: Brine could not be reached or failed to answer. Nothing was planned; try again.'],
  ['gets a 500', route => route.fulfill({ status: 500, body: 'internal detail' }), 'Plan unavailable: Brine could not be reached or failed to answer. Nothing was planned; try again.'],
  ['finds the session expired', route => route.fulfill({ status: 401, body: 'Unauthorized' }), 'Your session may have expired. Sign in again and plan again. Nothing was sent.'],
  ['gets another 4xx', route => route.fulfill({ status: 404, contentType: 'text/plain', body: 'stack not found\n' }), 'stack not found Nothing was planned.'],
]) {
  test(`a Plan that ${name} replaces the spinner with why`, async ({ page }) => {
    await page.route('**/web/stacks/observability/host/plan', answer);
    await page.goto(new URL('/stacks/observability', base).href);
    await page.locator('#host-plan-button').click();
    const result = page.locator('#plan-result');
    await expect(result.locator('[data-host-plan-failed]')).toHaveText(want);
    await expect(result).not.toContainText('Planning on the host');
    await expect(result).not.toContainText('internal detail');
    await expect(page.locator('#host-plan-button')).toBeEnabled();
  });
}
