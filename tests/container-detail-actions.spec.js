const { test, expect } = require('@playwright/test');
const base = process.env.BRINE_FIXTURE_BASE_URL;
const confirmStop = page => page.getByRole('dialog', { name: 'Emergency stop' }).getByRole('button', { name: 'Emergency stop' }).press('Enter');

test('container detail updates state and status from one action response', async ({ page }) => {
  let release, started, requests = 0;
  const held = new Promise(resolve => { release = resolve; });
  const begun = new Promise(resolve => { started = resolve; });
  await page.route('**/web/containers/*/start?view=state', async route => {
    requests++; started(); await held;
    await route.fulfill({ status: 200, contentType: 'text/html', body: '<span class="ui-status">running</span><div id="container-status" hx-swap-oob="innerHTML">Up just now</div><span id="container-run-state" data-state="running" hidden hx-swap-oob="outerHTML"></span>' });
  });
  await page.goto(new URL('/containers/jellyfin', base).href);
  const actions = page.locator('#container-detail-actions');
  await actions.getByRole('button', { name: 'Start', exact: true }).click(); await begun;
  await expect(actions.getByRole('button', { name: 'Stop' })).toBeDisabled();
  await actions.getByRole('button', { name: 'Stop' }).evaluate(el => el.click());
  expect(requests).toBe(1);
  release();
  await expect(page.locator('#container-state')).toHaveText('running');
  await expect(page.locator('#container-status')).toHaveText('Up just now');
  await expect(page.locator('#container-state tr')).toHaveCount(0);
  await expect(actions.getByRole('button', { name: 'Stop' })).toBeEnabled();
  // It runs now, so Start is off, with the reason.
  await expect(actions.getByRole('button', { name: 'Start', exact: true })).toHaveAttribute('aria-disabled', 'true');
  await expect(actions.getByRole('button', { name: 'Start', exact: true })).toHaveAccessibleDescription('It is already running');
});

test('container detail keeps Start off while the container runs, and on once it stops', async ({ page }) => {
  let starts = 0;
  await page.route('**/web/containers/*/start?view=state', route => { starts++; return route.fulfill({ status: 500 }); });
  await page.route('**/web/containers/*/stop?view=state', route => route.fulfill({ status: 200, contentType: 'text/html', body: '<span class="ui-status">exited</span><div id="container-status" hx-swap-oob="innerHTML">Exited just now</div><span id="container-run-state" data-state="exited" hidden hx-swap-oob="outerHTML"></span>' }));
  await page.goto(new URL('/containers/grafana', base).href);
  const actions = page.locator('#container-detail-actions');
  const start = actions.getByRole('button', { name: 'Start', exact: true });
  await expect(start).toHaveAttribute('aria-disabled', 'true');
  await expect(start).toHaveAccessibleDescription('It is already running');
  // Playwright will not click a disabled button, so the click and the key are
  // sent as a person's would be.
  await start.evaluate(el => el.click());
  await start.evaluate(el => el.focus()); await page.keyboard.press('Enter');
  await page.waitForTimeout(300);
  expect(starts).toBe(0);
  await actions.getByRole('button', { name: 'Stop' }).click();
  await confirmStop(page);
  await expect(page.locator('#container-status')).toHaveText('Exited just now');
  await expect(start).not.toHaveAttribute('aria-disabled', 'true');
});

for (const failure of ['network', 'http']) {
  test(`container detail warns on ${failure} action failure`, async ({ page }, testInfo) => {
    await page.setViewportSize({ width: 390, height: 850 });
    let requests = 0;
    let release;
    const recovery = new Promise(resolve => { release = resolve; });
    await page.route('**/web/containers/*/stop?view=state', async route => {
      requests++;
      if (requests === 1) return failure === 'network' ? route.abort() : route.fulfill({ status: 502 });
      await recovery;
      await route.fulfill({ status: 200, contentType: 'text/html', body: '<span class="ui-status">exited</span><div id="container-status" hx-swap-oob="innerHTML">Exited just now</div>' });
    });
    await page.goto(new URL('/containers/grafana', base).href);
    const stop = page.locator('#container-detail-actions').getByRole('button', { name: 'Stop' });
    await stop.focus(); await page.keyboard.press('Enter');
    await confirmStop(page);
    const warning = page.locator('#container-detail-uncertain');
    await expect(warning).toBeVisible();
    await expect(warning).toContainText('Not confirmed');
    await warning.getByRole('button', { name: 'Not confirmed' }).click();
    await expect(warning).toContainText('may be out of date');
    await expect(warning.getByRole('link', { name: 'Reload' })).toHaveAttribute('href', /\/containers\//);
    expect(requests).toBe(1);
    await page.screenshot({ path: testInfo.outputPath('container-detail-uncertain.png') });

    await stop.click();
    await confirmStop(page);
    await expect(stop).toBeDisabled();
    await expect(warning).toBeVisible();
    release();
    await expect(warning).toBeHidden();
    await expect(page.locator('#container-state')).toHaveText('exited');
    await expect(page.locator('#container-status')).toHaveText('Exited just now');
    expect(requests).toBe(2);
  });
}

test('a container\'s buttons read Restart, Stop, Start, and Start is filled only when it is stopped', async ({ page }) => {
  for (const [name, filled] of [['jellyfin', true], ['grafana', false]]) {
    await page.goto(new URL(`/containers/${name}`, base).href);
    const buttons = page.locator('#container-detail-actions [data-detail-action]');
    expect(await buttons.evaluateAll(list => list.map(b => b.getAttribute('hx-post').split('?')[0].split('/').pop()))).toEqual(['restart', 'stop', 'start']);
    await expect(page.locator('[data-start-button]')).toHaveClass(filled ? /ui-button-primary/ : /ui-button-outline/);
  }
});
