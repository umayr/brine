const { test, expect } = require('@playwright/test');
const base = process.env.BRINE_FIXTURE_BASE_URL;

test('log viewer bounds rows and UTF-8 text, snapshots while paused, and never reconnects automatically', async ({ page }) => {
  await page.addInitScript(() => {
    window.logStreams = [];
    window.EventSource = class {
      constructor(url) { this.url = url; window.logStreams.push(this); this.listeners = {}; }
      addEventListener(name, fn) { this.listeners[name] = fn; }
      close() { this.closed = true; }
    };
  });
  await page.goto(new URL('/containers/grafana', base).href);
  await page.evaluate(() => { for (let i = 0; i < 1001; i++) window.logStreams[0].onmessage({ data: `<div class="log-line">line ${i}</div>` }); });
  await expect(page.locator('#log-container .log-line')).toHaveCount(1000);
  await expect(page.locator('#log-container .log-line').first()).toHaveText('line 1');
  await page.locator('#log-filter').fill('line 1000');
  await expect(page.locator('#log-container .log-line').last()).toBeVisible();
  await page.locator('#log-filter').fill('');
  await page.getByRole('button', { name: 'clear', exact: true }).click();
  await page.evaluate(() => {
    for (const letter of ['é', 'ç']) window.logStreams[0].onmessage({ data: `<div class="log-line">${letter.repeat(300000)}</div>` });
  });
  await expect(page.locator('#log-container .log-line')).toHaveCount(1);
  await expect(page.locator('#log-retention')).toBeVisible();

  const follow = page.locator('#follow-toggle');
  const status = page.locator('#log-status');
  const connection = () => page.evaluate(() => window.logStreams.map(s => ({ url: s.url, closed: !!s.closed })));
  await follow.uncheck();
  await expect(status).toContainText('paused');
  expect(await connection()).toEqual([{ url: expect.stringContaining('follow=1'), closed: true }]);
  await page.getByRole('button', { name: 'reload', exact: true }).click();
  await page.locator('#tail-select').selectOption('500');
  expect((await connection()).map(s => s.url.split('?')[1])).toEqual(['tail=100&follow=1', 'tail=100&follow=0', 'tail=500&follow=0']);
  await page.evaluate(() => {
    window.logStreams[1].listeners['stream-error'](); // stale request must not update current state
    window.logStreams[2].listeners.done();
  });
  await expect(status).toHaveText('snapshot loaded');
  await expect(follow).not.toBeChecked();
  await follow.check();
  await page.evaluate(() => window.logStreams[3].onerror());
  await expect(status).toContainText('disconnected — reload');
  expect(await connection()).toHaveLength(4);
  expect((await connection()).every(s => s.closed)).toBe(true);
});

test('a stream that sends no line says so, and a failed one says nothing about the log', async ({ page }) => {
  await page.addInitScript(() => {
    window.logStreams = [];
    window.EventSource = class {
      constructor() { window.logStreams.push(this); this.listeners = {}; }
      addEventListener(name, fn) { this.listeners[name] = fn; }
      close() {}
    };
  });
  await page.goto(new URL('/containers/grafana', base).href);
  const empty = page.locator('#log-empty');
  await expect(empty).toBeHidden();
  await page.evaluate(() => window.logStreams[0].onopen());
  await expect(empty).toHaveText('No log lines yet.');
  await page.evaluate(() => window.logStreams[0].listeners.done());
  await expect(empty).toHaveText('The engine sent no log lines.');
  await page.getByRole('button', { name: 'reload', exact: true }).click();
  await page.evaluate(() => window.logStreams[1].listeners['stream-error']());
  await expect(empty).toBeHidden();
  await page.getByRole('button', { name: 'reload', exact: true }).click();
  await page.evaluate(() => { window.logStreams[2].onopen(); window.logStreams[2].onmessage({ data: '<div class="log-line">hello</div>' }); });
  await expect(empty).toBeHidden();
});
