const { test, expect } = require('@playwright/test');

const local = process.env.BRINE_FIXTURE_BASE_URL;
const remote = process.env.BRINE_REMOTE_FIXTURE_BASE_URL;
const password = process.env.BRINE_VISUAL_PASSWORD;
const container = 'a'.repeat(64);

async function signIn(page, base) {
  await page.goto(new URL('/login', base).href);
  await page.getByLabel('Username').fill('admin');
  await page.getByLabel('Password').fill(password);
  await page.getByRole('button', { name: /sign in|log in/i }).click();
  await expect(page).toHaveURL(new URL('/', base).href);
}

async function noHorizontalOverflow(page) {
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
  expect(overflow).toBeLessThanOrEqual(0);
}

test.describe('local only', () => {
  test.skip(!local, 'Read-only fixture required');

  test('lists the local target first and reachable, with no remote controls', async ({ page }) => {
    await page.goto(local + '/targets');
    await expect(page.getByRole('heading', { name: 'Targets', level: 1 })).toBeVisible();
    const nav = page.getByRole('navigation', { name: 'Main navigation', exact: true });
    await expect(nav.getByRole('link', { name: 'Targets', exact: true })).toHaveAttribute('aria-current', 'page');
    const rows = page.locator('tr[data-row]');
    await expect(rows).toHaveCount(1);
    await expect(rows.first()).toContainText('Local');
    await expect(rows.first()).toContainText('docker');
    await expect(rows.first().locator('.ui-badge')).toHaveText('Reachable');
    await expect(rows.first()).toContainText('Configured only; target negotiation and readiness not established');
    await expect(page.getByRole('link', { name: 'Pair target' })).toHaveCount(0);
    await expect(page.getByText('Remote targets are not enabled on this Brine.')).toBeVisible();
  });

  test('g t and the palette reach Targets from anywhere', async ({ page }) => {
    await page.goto(local + '/images');
    await page.keyboard.press('g');
    await page.keyboard.press('t');
    await expect(page).toHaveURL(local + '/targets');
    await page.goto(local + '/');
    await page.keyboard.press('ControlOrMeta+k');
    await page.locator('#palette-input').fill('targets');
    await page.keyboard.press('Enter');
    await expect(page).toHaveURL(local + '/targets');
  });

  test('Enter on the selected row opens local containers', async ({ page }) => {
    await page.goto(local + '/targets');
    await page.keyboard.press('j');
    await expect(page.locator('tr[data-row]').first()).toHaveAttribute('aria-selected', 'true');
    await page.keyboard.press('Enter');
    await expect(page).toHaveURL(local + '/containers');
  });
});

test.describe('with remote hosts', () => {
  test.skip(!remote || !password, 'Requires the synthetic remote fixture');

  test('shows each reported state distinctly and never invents reachability', async ({ page }) => {
    await signIn(page, remote);
    await page.goto(remote + '/targets');
    await expect(page.locator('tr[data-row]')).toHaveCount(7);
    await expect(page.locator('tr[data-row]').first()).toHaveAttribute('id', 'target-local');
    const row = name => page.locator('tr[data-row]', { hasText: name });
    await expect(row('alpha-box').locator('.ui-badge')).toHaveText('enrolled');
    await expect(row('alpha-box')).toContainText('Read and deploy');
    await expect(row('alpha-box')).toContainText('Live availability is checked when inventory is opened.');
    await expect(row('empty-box')).toContainText('Read and deploy');
    // An old SSH entry is read-only and has no actions, never a usable target.
    const ssh = row('ssh-box');
    await expect(ssh.locator('.ui-badge')).toHaveClass(/ui-badge-warn/);
    await expect(ssh).toContainText('SSH target');
    await expect(ssh).toContainText('Not supported');
    await expect(ssh.getByRole('link')).toHaveCount(0);
    await expect(row('offline-box').locator('.ui-badge')).toHaveClass(/ui-badge-err/);
    await expect(row('retired-box').locator('.ui-badge')).toHaveClass(/ui-badge-warn/);
    await expect(row('mystery-box').locator('.ui-badge')).toHaveClass(/ui-badge-unknown/);
    await expect(row('mystery-box')).toContainText('Not confirmed by the registry.');
    await expect(page.locator('.ui-badge-ok')).toHaveCount(1); // only the local engine observation
    await expect(page.getByRole('columnheader', { name: 'Last seen' })).toHaveCount(0);
    await expect(page.locator('.ui-chart, canvas, svg.spark')).toHaveCount(0); // no host metrics exist
  });

  test('keyboard opens a host inventory inside the shell, and the shell is intact there', async ({ page }) => {
    await signIn(page, remote);
    await page.goto(remote + '/targets');
    await page.keyboard.press('j');
    await page.keyboard.press('j');
    await expect(page.locator('tr[data-row]').nth(1)).toHaveAttribute('aria-selected', 'true');
    await page.keyboard.press('Enter');
    await expect(page).toHaveURL(remote + '/remote/inventory?host=alpha-box');
    await expect(page.getByRole('heading', { name: 'Dill-managed containers on alpha-box' })).toBeVisible();
    await expect(page.getByRole('navigation', { name: 'Main navigation', exact: true }).getByRole('link', { name: 'Targets' })).toHaveAttribute('aria-current', 'page');
    await page.keyboard.press('ControlOrMeta+k');
    await expect(page.locator('#palette')).toBeVisible();
    await page.keyboard.press('Escape');
    await page.keyboard.press('g');
    await page.keyboard.press('t');
    await expect(page).toHaveURL(remote + '/targets');
  });

  test('remote inventory separates a count, zero, unknown and not reported', async ({ page }) => {
    await signIn(page, remote);
    await page.goto(remote + '/remote/inventory?host=alpha-box');
    const item = name => page.locator('.rmt-list > li', { hasText: name });
    await expect(item('web-1').locator('.rmt-restarts')).toHaveText('Restarts: 3');
    await expect(item('cron-1').locator('.rmt-restarts')).toHaveText('Restarts: 0');
    await expect(item('worker-1').locator('.rmt-restarts')).toHaveText('Restarts: unknown');
    await expect(item('worker-1').locator('.rmt-restarts')).toHaveAttribute('data-restarts', 'unknown');
    await expect(item('legacy-1').locator('.rmt-restarts')).toHaveText('Restarts: not reported by this agent');
    await expect(item('legacy-1').locator('.rmt-restarts')).toHaveAttribute('data-restarts', 'not-reported');
  });

  test('Pair target opens the HTTPS pairing form and the SSH enrollment page is gone', async ({ page }) => {
    await signIn(page, remote);
    await page.goto(remote + '/targets');
    await page.getByRole('link', { name: 'Pair target' }).click();
    await expect(page).toHaveURL(remote + '/remote');
    await expect(page.locator('form[action="/remote/pair"] input[name="_csrf"]')).toHaveCount(1);
    await expect(page.getByRole('link', { name: /Enroll/ })).toHaveCount(0);
    for (const path of ['/remote/enrollment', '/remote/reveal/review']) {
      expect((await page.request.get(remote + path)).status()).toBe(404);
    }
  });

  test('an old SSH entry on the remote hosts page has no actions', async ({ page }) => {
    await signIn(page, remote);
    await page.goto(remote + '/remote');
    const card = page.locator('.rmt-host', { hasText: 'ssh-box' });
    await expect(card).toContainText('no longer supported');
    await expect(card.getByRole('link')).toHaveCount(0);
    await expect(card.getByRole('button')).toHaveCount(0);
  });

  test('remote pages work with JavaScript disabled and expose no reveal control', async ({ browser }) => {
    const context = await browser.newContext({ javaScriptEnabled: false });
    const page = await context.newPage();
    await signIn(page, remote); // the sign-in form posts without script
    await page.goto(remote + '/remote/inspect?host=alpha-box&container=' + container);
    await expect(page.getByText('Inspection metadata, including commands, paths and health tests, may contain secrets.', { exact: false })).toBeVisible();
    await expect(page.getByRole('button', { name: 'Review environment reveal' })).toHaveCount(0);
    await expect(page.getByRole('button', { name: 'Reveal values' })).toHaveCount(0);
    await context.close();
  });

  for (const theme of ['dark', 'light']) {
    for (const width of [1440, 390]) {
      test(`Targets and remote pages fit at ${width}px in ${theme} mode`, async ({ browser }) => {
        const context = await browser.newContext({ viewport: { width, height: 900 } });
        await context.addInitScript(value => localStorage.setItem('theme', value), theme);
        const page = await context.newPage();
        await signIn(page, remote);
        for (const path of ['/targets', '/remote', '/remote/inventory?host=alpha-box', '/remote/inspect?host=alpha-box&container=' + container]) {
          await page.goto(remote + path);
          await expect(page.locator('html')).toHaveAttribute('data-theme', theme);
          await noHorizontalOverflow(page);
        }
        await page.goto(remote + '/targets');
        // Row actions stay visible on a narrow screen.
        const inventory = page.locator('tr[data-row]', { hasText: 'alpha-box' }).getByRole('link', { name: /Dill inventory on alpha-box/ });
        await expect(inventory).toBeVisible();
        await expect(page.locator('tr[data-row]', { hasText: 'alpha-box' }).getByRole('link', { name: /Deploy a project to alpha-box/ })).toBeVisible();
        if (width === 390) await expect(page.locator('.ui-table thead')).toBeHidden();
        await context.close();
      });
    }
  }
});
