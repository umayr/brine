const { test, expect } = require('@playwright/test');
const parts = require('./host-parts');
const { stackPath, webStackPath } = require('./helpers/stack.cjs');

const { record, sent, line } = parts;

const baseURL = process.env.BRINE_FIXTURE_BASE_URL;
test.skip(!baseURL, 'Set BRINE_FIXTURE_BASE_URL to run populated fixture checks');

// Every stack on this machine is planned, reviewed and applied through Brine's
// own agent. The server's answers are scripted here; the page script is real.
const planRoute = `**${webStackPath('observability')}/host/plan`;
const review = parts.review('observability');

test('a new plan request shows progress instead of an earlier plan', async ({ page }) => {
  let release, requests = 0;
  const held = new Promise(resolve => { release = resolve; });
  await page.route(planRoute, async route => {
    if (++requests === 1) return route.fulfill({ body: '<div>Prior plan</div>', contentType: 'text/html' });
    await held;
    await route.fulfill({ body: '<div>Current plan</div>', contentType: 'text/html' });
  });
  await page.goto(new URL(stackPath('observability'), baseURL).href);
  const plan = page.locator('#host-plan-button');
  await plan.click();
  await expect(page.locator('#plan-result')).toContainText('Prior plan');
  await plan.click();
  await expect(page.locator('#plan-result')).toHaveText('Planning');
  await expect(plan).toBeDisabled();
  release();
  await expect(page.locator('#plan-result')).toContainText('Current plan');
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
  await page.goto(new URL(stackPath('observability'), baseURL).href);
  const plan = page.locator('#host-plan-button');
  await plan.click(); await begun;
  await plan.evaluate(el => el.click());
  await page.keyboard.press('p');
  release();
  await expect(page.locator('#plan-result')).toContainText('Only plan');
  expect(requests).toBe(1);
});

for (const [outcome, level, words] of [
  ['success', 'done', 'Deployed'],
  ['failure', 'wrong', 'Deploy failed, rolled back'],
  ['an unknown outcome', 'unknown', 'Deploy outcome unknown'],
  ['a cancelled run', 'wrong', 'Deploy cancelled'],
]) {
  test(`apply is sent once and the host's record decides: ${outcome}`, async ({ page }) => {
    let applies = 0, release;
    const held = new Promise(resolve => { release = resolve; });
    await page.route(planRoute, route => route.fulfill({ body: review, contentType: 'text/html' }));
    await page.route(`**${webStackPath('observability')}/host/apply`, async route => {
      applies++;
      await held;
      return route.fulfill(sent);
    });
    await page.route(`**${webStackPath('observability')}/host/status**`, route => route.fulfill({ contentType: 'text/html', body: record(level, words) }));
    await page.goto(new URL(stackPath('observability'), baseURL).href);
    await page.locator('#host-plan-button').click();
    const apply = page.locator('[data-host-apply-button]');
    await expect(apply).toBeVisible();
    await apply.click();
    // Held while it runs: the review cannot be applied twice.
    await expect(apply).toBeDisabled();
    await expect(page.locator('#host-plan-button')).toBeEnabled();
    release();
    await expect(line(page)).toHaveAttribute('data-level', level);
    await expect(line(page).locator('[data-host-outcome]')).toHaveText(words);
    await expect(page.locator('#stack-deploy-says')).toHaveText(words);
    await expect(page.locator('[data-host-apply]')).toHaveCount(0);
    expect(applies).toBe(1);
  });
}

// What the server refuses is told on the plan, which was not sent and stays.
async function refused(page, headers) {
  let applies = 0;
  await page.route(planRoute, route => route.fulfill({ body: review, contentType: 'text/html' }));
  await page.route(`**${webStackPath('observability')}/host/apply`, route => {
    applies++;
    return route.fulfill({ status: 409, headers: { 'Content-Type': 'text/plain', ...headers }, body: 'The host says no. Nothing was sent.' });
  });
  await page.goto(new URL(stackPath('observability'), baseURL).href);
  await page.locator('#host-plan-button').click();
  await page.locator('[data-host-apply-button]').click();
  const why = page.locator('[data-host-refusal]');
  await why.getByRole('button').click();
  await expect(why).toContainText('The host says no. Nothing was sent.');
  await expect(line(page)).toHaveCount(0);
  expect(applies).toBe(1);
  return why;
}

test('an apply refused before anything was sent says so and can be applied again', async ({ page }) => {
  const why = await refused(page, {});
  await expect(why.getByRole('button')).toHaveText('Not sent');
  await expect(page.getByRole('button', { name: 'Apply to this host' })).toBeEnabled();
});

test('a plan that is out of date can only be made again', async ({ page }) => {
  const why = await refused(page, { 'X-Brine-Plan': 'out-of-date' });
  await expect(why.getByRole('button')).toHaveText('Plan out of date');
  await expect(page.getByRole('button', { name: 'Apply to this host' })).toHaveCount(0);
  let plans = 0;
  await page.route(planRoute, route => { plans++; return route.fulfill({ body: review, contentType: 'text/html' }); });
  await page.getByRole('button', { name: 'Plan again' }).click();
  await expect(page.getByRole('button', { name: 'Apply to this host' })).toBeEnabled();
  await expect(why).toBeEmpty();
  expect(plans).toBe(1);
});

test('a lost apply connection reads the host record and is never sent again', async ({ page }) => {
  let applies = 0, away = true;
  await page.route(planRoute, route => route.fulfill({ body: review, contentType: 'text/html' }));
  await page.route(`**${webStackPath('observability')}/host/apply`, route => { applies++; return route.abort(); });
  await page.route(`**${webStackPath('observability')}/host/status**`, route => away ? route.abort() : route.fulfill({ contentType: 'text/html', body: record('unknown', 'Deploy outcome unknown') }));
  await page.goto(new URL(stackPath('observability'), baseURL).href);
  await page.locator('#host-plan-button').click();
  await page.locator('[data-host-apply-button]').click();
  await expect(line(page).locator('[data-host-outcome]')).toHaveText('Connection lost, checking');
  await expect(line(page)).toHaveAttribute('data-level', 'unknown');
  await line(page).getByRole('button').click();
  await expect(line(page)).toContainText('never sent again');
  away = false;
  await expect(line(page).locator('[data-host-outcome]')).toHaveText('Deploy outcome unknown');
  await expect(page.locator('[data-host-apply]')).toHaveCount(0);
  expect(applies).toBe(1);
});

for (const width of [1440, 390]) {
  test(`at ${width} px an applied plan gives way to its line, by keyboard alone`, async ({ page }) => {
    await page.setViewportSize({ width, height: 800 });
    await page.route(planRoute, route => route.fulfill({ body: review.replace('<form', '<div style="height: 2000px">container web-app</div><form'), contentType: 'text/html' }));
    await page.route(`**${webStackPath('observability')}/host/apply`, route => route.fulfill(sent));
    await page.route(`**${webStackPath('observability')}/host/status**`, route => route.fulfill({ contentType: 'text/html', body: record('done', 'Deployed') }));
    await page.goto(new URL(stackPath('observability'), baseURL).href);
    await page.locator('#host-plan-button').click();
    await page.locator('[data-host-apply-button]').press('Enter');
    await expect(line(page).locator('[data-host-outcome]')).toHaveText('Deployed');
    await expect(line(page)).toBeInViewport();
    await expect(line(page)).toBeFocused();
    await expect(page.locator('#panel-Plan')).toBeHidden();
    await expect(page.locator('#tab-Plan')).toBeHidden();
    await page.keyboard.press('Tab');
    await page.keyboard.press('Enter');
    await expect(line(page).locator('[data-host-log]')).toContainText('applying…');
  });

  test(`at ${width} px closing a plan brings one back to where it was asked for`, async ({ page }) => {
    await page.setViewportSize({ width, height: 800 });
    await page.route(planRoute, route => route.fulfill({ body: review, contentType: 'text/html' }));
    await page.goto(new URL(`${stackPath('observability')}?tab=compose`, baseURL).href);
    const plan = page.locator('#host-plan-button');
    await plan.focus();
    await page.keyboard.press('Enter');
    await expect(page.locator('#panel-Plan')).toBeVisible();
    await expect(page.locator('[data-plan-heading]')).toBeFocused();
    await page.keyboard.press('Escape');
    await expect(page.locator('#panel-Plan')).toBeHidden();
    await expect(page.locator('#panel-Compose')).toBeVisible();
    await expect(plan).toBeFocused();
    // An Escape with nothing left to close leaves the page.
    await page.mouse.move(0, 0);
    await page.evaluate(() => document.activeElement.blur());
    await page.keyboard.press('Escape');
    await expect(page).toHaveURL(new URL('/stacks', baseURL).href);
  });
}

test('after an apply the stack header is read again', async ({ page }) => {
  await page.route(planRoute, route => route.fulfill({ body: review, contentType: 'text/html' }));
  await page.route(`**${webStackPath('observability')}/host/apply`, route => route.fulfill(sent));
  await page.route(`**${webStackPath('observability')}/host/status**`, route => route.fulfill({ contentType: 'text/html', body: record('done', 'Deployed') }));
  const url = new URL(stackPath('observability'), baseURL).href;
  await page.goto(url);
  await page.route(url, async route => {
    const response = await route.fetch();
    return route.fulfill({ response, body: (await response.text()).replace('<dt>Deployed</dt>', '<dt>Deployed, read again</dt>') });
  });
  await page.locator('#host-plan-button').click();
  await page.locator('[data-host-apply-button]').click();
  await expect(page.locator('#stack-deploy-facts')).toContainText('read again');
});

test('a size in a plan says its bytes on focus and tap', async ({ page }) => {
  await page.route(planRoute, route => route.fulfill({ contentType: 'text/html', body:
    '<span class="relative-time"><span data-exact tabindex="0" title="268435456 bytes">256 MiB</span><span class="exact-time" hidden>268435456 bytes</span></span>' }));
  await page.goto(new URL(stackPath('observability'), baseURL).href);
  await page.locator('#host-plan-button').click();
  const size = page.locator('#plan-result [data-exact]'), exact = page.locator('#plan-result .exact-time');
  await expect(exact).toBeHidden();
  await size.focus();
  await expect(exact).toBeVisible();
  await size.blur();
  await expect(exact).toBeHidden();
  await size.click();
  await expect(exact).toBeVisible();
});
