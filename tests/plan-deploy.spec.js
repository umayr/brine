const { test, expect } = require('@playwright/test');

const baseURL = process.env.BRINE_FIXTURE_BASE_URL;
test.skip(!baseURL, 'Set BRINE_FIXTURE_BASE_URL to run populated fixture checks');

// Every stack on this machine is planned, reviewed and applied through Brine's
// own agent. The server's answers are scripted here; the page script is real.
const planRoute = '**/web/stacks/observability/host/plan';
const review = `<section class="stack-plan ui-panel stack-host-review" data-host-review data-stack="observability" data-request="${'a'.repeat(32)}">
  <form class="stack-host-apply" data-host-apply onsubmit="return hostApply(event, this)"><input type="hidden" name="request" value="${'a'.repeat(32)}"><button type="submit" data-host-apply-button>Apply to this host</button></form>
  <p data-host-refusal role="status" hidden></p><pre data-host-log hidden></pre><div data-host-final></div></section>`;

test('a new plan request shows progress instead of an earlier plan', async ({ page }) => {
  let release, requests = 0;
  const held = new Promise(resolve => { release = resolve; });
  await page.route(planRoute, async route => {
    if (++requests === 1) return route.fulfill({ body: '<div>Prior plan</div>', contentType: 'text/html' });
    await held;
    await route.fulfill({ body: '<div>Current plan</div>', contentType: 'text/html' });
  });
  await page.goto(new URL('/stacks/observability', baseURL).href);
  const plan = page.locator('#host-plan-button');
  await plan.click();
  await expect(page.locator('#plan-result')).toHaveText('Prior plan');
  await plan.click();
  await expect(page.locator('#plan-result')).toHaveText('Planning on the host…');
  await expect(plan).toBeDisabled();
  release();
  await expect(page.locator('#plan-result')).toHaveText('Current plan');
  await expect(plan).toBeEnabled();
});

test('a second Plan request while one is pending is dropped, never racing the first', async ({ page }) => {
  let release, started, requests = 0;
  const held = new Promise(resolve => { release = resolve; });
  const begun = new Promise(resolve => { started = resolve; });
  await page.route(planRoute, async route => {
    requests++;
    started();
    await held;
    return route.fulfill({ body: '<div>Only plan</div>', contentType: 'text/html' });
  });
  await page.goto(new URL('/stacks/observability', baseURL).href);
  const plan = page.locator('#host-plan-button');
  await plan.click(); await begun;
  await plan.evaluate(el => el.click());
  await page.keyboard.press('p');
  release();
  await expect(page.locator('#plan-result')).toHaveText('Only plan');
  expect(requests).toBe(1);
});

for (const [outcome, record, label] of [
  ['success', 'Succeeded', 'Succeeded'],
  ['failure', 'Failed', 'Failed'],
  ['an unknown outcome', 'Unknown', 'Unknown'],
  ['a cancelled run', 'Cancelled', 'Cancelled'],
]) {
  test(`apply is sent once and the host's record decides: ${outcome}`, async ({ page }) => {
    let applies = 0, release;
    const held = new Promise(resolve => { release = resolve; });
    await page.route(planRoute, route => route.fulfill({ body: review, contentType: 'text/html' }));
    await page.route('**/web/stacks/observability/host/apply', async route => {
      applies++;
      await held;
      return route.fulfill({ status: 200, headers: { 'Content-Type': 'text/plain', 'X-Brine-Host-Apply': 'sent' }, body: 'applying…\n' });
    });
    await page.route('**/web/stacks/observability/host/status**', route => route.fulfill({
      contentType: 'text/html', body: `<section data-host-record><span data-host-outcome>${record}</span></section>`,
    }));
    await page.goto(new URL('/stacks/observability', baseURL).href);
    await page.locator('#host-plan-button').click();
    const apply = page.locator('[data-host-apply-button]');
    await expect(apply).toBeVisible();
    await apply.click();
    // Held while it runs: the review cannot be applied twice.
    await expect(apply).toBeDisabled();
    await expect(page.locator('#host-plan-button')).toBeEnabled();
    release();
    await expect(page.locator('[data-host-final] [data-host-record]')).toHaveText(label);
    await expect(page.locator('[data-host-apply]')).toBeHidden();
    // Only the host's record says how it ended, whatever the log said.
    if (record !== 'Succeeded') await expect(page.locator('[data-host-final]')).not.toContainText('Succeeded');
    expect(applies).toBe(1);
  });
}

test('an apply refused before anything was sent says so and can be applied again', async ({ page }) => {
  let applies = 0;
  await page.route(planRoute, route => route.fulfill({ body: review, contentType: 'text/html' }));
  await page.route('**/web/stacks/observability/host/apply', route => {
    applies++;
    return route.fulfill({ status: 409, contentType: 'text/plain', body: 'The review is out of date. Plan again. Nothing was sent.' });
  });
  await page.goto(new URL('/stacks/observability', baseURL).href);
  await page.locator('#host-plan-button').click();
  const apply = page.locator('[data-host-apply-button]');
  await apply.click();
  await expect(page.locator('[data-host-refusal]')).toHaveText('The review is out of date. Plan again. Nothing was sent.');
  await expect(page.locator('[data-host-log]')).toBeHidden();
  await expect(page.locator('[data-host-final]')).toBeEmpty();
  await expect(apply).toBeEnabled();
  expect(applies).toBe(1);
});

test('a lost apply connection reads the host record and is never sent again', async ({ page }) => {
  let applies = 0;
  await page.route(planRoute, route => route.fulfill({ body: review, contentType: 'text/html' }));
  await page.route('**/web/stacks/observability/host/apply', route => { applies++; return route.abort(); });
  await page.route('**/web/stacks/observability/host/status**', route => route.fulfill({
    contentType: 'text/html', body: '<section data-host-record><span data-host-outcome>Unknown</span></section>',
  }));
  await page.goto(new URL('/stacks/observability', baseURL).href);
  await page.locator('#host-plan-button').click();
  await page.locator('[data-host-apply-button]').click();
  await expect(page.locator('[data-host-log]')).toContainText('The request is not sent again');
  await expect(page.locator('[data-host-final] [data-host-record]')).toHaveText('Unknown');
  await expect(page.locator('[data-host-apply]')).toBeHidden();
  expect(applies).toBe(1);
});

for (const width of [1440, 390]) {
  test(`at ${width} px a finished plan folds above its result, and Escape closes it before it leaves the page`, async ({ page }) => {
    await page.setViewportSize({ width, height: 800 });
    const long = review.replace('<form', `<div class="stack-plan-head"><h2 class="ui-section-title" tabindex="-1" data-plan-heading>Plan</h2><span>1 change</span></div>
      <label><input type="checkbox" data-replan data-action="up"> Roll back if it fails</label><div style="height: 2000px">container web-app</div><form`);
    await page.route(planRoute, route => route.fulfill({ body: long, contentType: 'text/html' }));
    await page.route('**/web/stacks/observability/host/apply', route => route.fulfill({ status: 200, headers: { 'Content-Type': 'text/plain', 'X-Brine-Host-Apply': 'sent' }, body: 'applying…\n' }));
    await page.route('**/web/stacks/observability/host/status**', route => route.fulfill({ contentType: 'text/html', body: '<section data-host-record><span data-host-outcome>Succeeded</span></section>' }));
    const url = new URL('/stacks/observability', baseURL).href;
    await page.goto(url);
    await page.locator('#host-plan-button').click();
    await page.locator('[data-host-apply-button]').press('Enter');
    await expect(page.locator('[data-host-final] [data-host-record]')).toBeInViewport();
    const plan = page.locator('[data-host-reviewed]');
    await expect(plan.locator('summary')).toHaveText('Plan · 1 change');
    await expect(plan.locator('summary')).toBeFocused();
    await expect(plan.getByText('container web-app')).toBeHidden();
    await page.keyboard.press('Enter');
    await expect(plan.getByText('container web-app')).toBeVisible();
    await expect(plan.getByRole('checkbox')).toBeDisabled();
    await expect(page.locator('[data-host-apply]')).toHaveCount(0);

    await page.keyboard.press('Enter');
    await page.keyboard.press('Escape');
    await expect(page.locator('#panel-Plan')).toBeHidden();
    expect(page.url()).toContain('/stacks/observability');
    // An open tooltip takes an Escape of its own.
    await page.mouse.move(0, 0);
    await page.evaluate(() => document.activeElement.blur());
    await page.keyboard.press('Escape');
    await expect(page).toHaveURL(new URL('/stacks', baseURL).href);
  });
}

test('after an apply the stack header is read again', async ({ page }) => {
  await page.route(planRoute, route => route.fulfill({ body: review, contentType: 'text/html' }));
  await page.route('**/web/stacks/observability/host/apply', route => route.fulfill({ status: 200, headers: { 'Content-Type': 'text/plain', 'X-Brine-Host-Apply': 'sent' }, body: 'applying…\n' }));
  await page.route('**/web/stacks/observability/host/status**', route => route.fulfill({ contentType: 'text/html', body: '<section data-host-record><span data-host-outcome>Succeeded</span></section>' }));
  const url = new URL('/stacks/observability', baseURL).href;
  await page.goto(url);
  await page.route(url, async route => {
    const response = await route.fetch();
    return route.fulfill({ response, body: (await response.text()).replace('<dt>Last deploy</dt>', '<dt>Last deploy, read again</dt>') });
  });
  await page.locator('#host-plan-button').click();
  await page.locator('[data-host-apply-button]').click();
  await expect(page.locator('#stack-deploy-facts')).toContainText('read again');
});
