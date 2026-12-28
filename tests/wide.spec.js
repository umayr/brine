const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

// A wide desktop window: the bar and the page share their sides, lists and charts
// grow, and what only such a window shows is read only there. The stacks are
// cmd/brine-fixture's; the hosts are cmd/brine-fixture-hosts', with and without
// a metrics history. Nothing here reaches an engine or a real host.
const stacks = process.env.BRINE_FIXTURE_BASE_URL;
const history = process.env.BRINE_HOSTS_HISTORY_BASE_URL;
const hosts = process.env.BRINE_HOSTS_FIXTURE_BASE_URL;
const password = process.env.BRINE_VISUAL_PASSWORD;

const sideways = page => page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);

// Where the bar's and the page's contents begin and end.
const edges = page => page.evaluate(() => {
  const bar = document.querySelector('.ui-shell'), main = document.querySelector('.ui-app-main');
  const inner = el => {
    const box = el.getBoundingClientRect(), style = getComputedStyle(el);
    return [box.left + parseFloat(style.paddingLeft), box.right - parseFloat(style.paddingRight)];
  };
  return {
    bar: inner(bar), main: inner(main),
    brand: document.querySelector('.ui-shell-brand').getBoundingClientRect().left,
    last: document.querySelector('.ui-shell-right').getBoundingClientRect().right,
    widest: Math.max(...[...main.children].map(c => c.getBoundingClientRect().right)),
  };
});

test.describe('stacks', () => {
  test.skip(!stacks, 'Fixture required');

  for (const width of [1440, 2170, 3840]) {
    test(`the bar and the page share their sides (${width}px)`, async ({ page }) => {
      await page.setViewportSize({ width, height: 1000 });
      for (const path of ['/', '/stacks', '/containers', '/resources/images']) {
        await page.goto(stacks + path);
        await expect(page.locator('.ui-app-main > *').first()).toBeVisible();
        const at = await edges(page);
        expect(at.main, path).toEqual(at.bar);
        expect(Math.abs(at.brand - at.main[0]), path).toBeLessThanOrEqual(1);
        expect(Math.abs(at.last - at.main[1]), path).toBeLessThanOrEqual(1);
        expect(Math.abs(at.widest - at.main[1]), `${path} fills the frame`).toBeLessThanOrEqual(1);
        // The frame stops at 2200px and is centred from there.
        expect(at.main[1] - at.main[0], path).toBeLessThanOrEqual(2201);
        expect(Math.abs(at.main[0] - (width - at.main[1])), path).toBeLessThanOrEqual(1);
      }
    });
  }

  test('nothing scrolls sideways from a phone to a 4K screen', async ({ page }) => {
    test.setTimeout(90000);
    for (const path of ['/', '/stacks', stackPath('observability'), '/containers', '/resources/images', '/stacks/new', `${stackPath('observability')}/edit`]) {
      await page.setViewportSize({ width: 390, height: 900 });
      await page.goto(stacks + path);
      for (const width of [390, 680, 1024, 1440, 1441, 1700, 2170, 3840]) {
        await page.setViewportSize({ width, height: 900 });
        await expect.poll(() => sideways(page), `${path} at ${width}`).toBeLessThanOrEqual(0);
      }
    }
  });

  test('each stack has its CPU and memory on a wide Dashboard, read once for all of them', async ({ page }) => {
    const asked = [];
    page.on('request', request => { if (new URL(request.url()).pathname.endsWith('/usage')) asked.push(new URL(request.url()).pathname); });
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(stacks + '/');
    await expect(page.locator('[data-stack="homepage"]')).toBeVisible();
    await page.waitForTimeout(2000);
    expect(asked, 'a laptop asks nothing more').toEqual([]);

    await page.setViewportSize({ width: 2170, height: 1380 });
    const row = page.locator('[data-stack="homepage"]');
    await expect(row.locator('[data-use="cpu"]')).toContainText('%');
    await expect(row.locator('[data-use="memory"]')).toContainText('iB');
    await page.locator('#view-table').click();
    await expect(page.locator('table.ui-tv [data-stack="homepage"] [data-use="cpu"]')).toContainText('%');
    await expect(page.locator('table.ui-tv th.ui-tv-use')).toHaveText(['CPU', 'Memory']);
    expect(new Set(asked)).toEqual(new Set(['/web/usage']));
    expect(asked.length).toBeLessThanOrEqual(2);
  });

  test('logs stand beside the containers on a very wide window, and are the Logs tab\'s', async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(stacks + stackPath('observability'));
    await expect(page.locator('#stack-containers')).toBeVisible();
    await expect(page.locator('#container-logs')).toBeHidden();

    await page.setViewportSize({ width: 2170, height: 1380 });
    const beside = page.locator('#stack-recent #container-logs');
    await expect(beside).toBeVisible();
    await expect(beside.locator('.log-line').first()).toBeVisible();
    const [left, right] = [await page.locator('.stack-main').boundingBox(), await beside.boundingBox()];
    expect(right.x).toBeGreaterThan(left.x + left.width);

    await page.getByRole('tab', { name: 'Logs' }).click();
    await expect(page.locator('#panel-Logs #container-logs .log-line').first()).toBeVisible();
    await page.getByRole('tab', { name: 'Overview' }).click();
    await expect(beside).toBeVisible();

    await page.setViewportSize({ width: 1440, height: 900 });
    await expect(page.locator('#container-logs')).toBeHidden();
  });
});

test.describe('hosts', () => {
  test.skip(!history || !hosts || !password, 'Hosts fixtures required');

  async function signIn(page, base) {
    await page.goto(new URL('/login', base).href);
    await page.getByLabel('Username').fill('admin');
    await page.getByLabel('Password').fill(password);
    await page.getByRole('button', { name: /sign in|log in/i }).click();
    await expect(page).toHaveURL(new URL('/', base).href);
  }
  const lines = page => page.locator('[data-chart-card="cpu"] path.ui-chart-line');
  const startsAt = page => lines(page).first().evaluate(path => path.getBBox().x);

  // A quarter of an hour recorded, with five minutes in the middle of it not.
  const recorded = () => {
    const now = Math.floor(Date.now() / 60000) * 60000;
    const points = [];
    for (let ago = 15; ago > 0; ago--) {
      const none = ago > 5 && ago <= 10;
      points.push({ start: new Date(now - ago * 60000).toISOString(), cpu: none ? null : 0.2, memory: none ? null : 0.4, disk: none ? null : 0.5, load: none ? null : 0.3 });
    }
    return { step_ms: 60000, points, recording: true };
  };

  test('with history, Live begins with what was recorded and never crosses a gap', async ({ page }) => {
    await page.route('**/history?range=1h', route => route.fulfill({ json: recorded() }));
    await page.setViewportSize({ width: 2170, height: 1380 });
    await signIn(page, history);
    await page.goto(new URL('/hosts/local', history).href);
    // The samples the fixture sends at once cover the last quarter of an hour, so they are put aside: what is recorded
    // shows where there is no sample.
    await expect(lines(page).first()).toBeVisible();
    await page.evaluate(() => {
      const state = window.brineHosts.state().get('local');
      state.points = state.points.slice(-1);
      window.brineHosts.render();
    });
    await expect.poll(() => lines(page).count()).toBeGreaterThanOrEqual(2);
    const chart = await page.locator('[data-chart="cpu"] svg').evaluate(svg => svg.getBoundingClientRect().width);
    expect(await startsAt(page)).toBeLessThan(chart / 3);
    // Nothing is drawn over the middle of the hole.
    const crossed = await lines(page).evaluateAll((paths, x) => paths.some(path => { const box = path.getBBox(); return box.x < x && box.x + box.width > x; }), 38 + (chart - 46) / 2);
    expect(crossed).toBe(false);

    const tops = await page.locator('[data-chart-card]').evaluateAll(cards => cards.map(card => Math.round(card.getBoundingClientRect().top)));
    expect(new Set(tops).size, 'four charts in one row').toBe(1);
    expect((await page.locator('[data-chart="cpu"]').boundingBox()).height).toBeGreaterThan(180);
    expect(await sideways(page)).toBeLessThanOrEqual(0);
  });

  test('a wide host page lists its busiest containers', async ({ page }) => {
    let asked = 0;
    page.on('request', request => { if (request.url().endsWith('/web/hosts/local/usage')) asked++; });
    await page.setViewportSize({ width: 1440, height: 900 });
    await signIn(page, history);
    await page.goto(new URL('/hosts/local', history).href);
    await expect(lines(page).first()).toBeVisible();
    await page.waitForTimeout(1500);
    expect(asked, 'a laptop asks nothing more').toBe(0);

    await page.setViewportSize({ width: 2170, height: 1380 });
    const names = page.locator('.hosts-busy-list li a');
    await expect(names.first()).toHaveText('photos-server-1');
    await expect(names.nth(1)).toHaveText('media-player-1');
    await expect(page.locator('.hosts-busy-list li').first()).toContainText('42.5%');
    expect(asked).toBe(1);
    await page.getByRole('link', { name: /^All \d+$/ }).focus();
    await page.keyboard.press('Enter');
    await expect(page).toHaveURL(new URL('/containers?host=local', history).href);
    for (const width of [390, 1440, 3840]) {
      await page.setViewportSize({ width, height: 900 });
      await page.goto(new URL('/hosts/local', history).href);
      await expect.poll(() => sideways(page), `at ${width}`).toBeLessThanOrEqual(0);
    }
  });

  test('without history, Live is the samples alone', async ({ page }) => {
    let asked = 0;
    page.on('request', request => { if (request.url().includes('/history')) asked++; });
    await page.setViewportSize({ width: 2170, height: 1380 });
    await signIn(page, hosts);
    await page.goto(new URL('/hosts', hosts).href);
    const id = await page.locator('[data-host-rows] [data-host][data-name="media"]').getAttribute('data-host');
    await page.goto(new URL(`/hosts/${id}`, hosts).href);
    await expect(lines(page).first()).toBeVisible();
    await expect(page.locator('[data-range="1h"]')).toBeDisabled();
    expect(asked).toBe(0);
  });
});
