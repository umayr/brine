const { test, expect } = require('@playwright/test');
const base = process.env.BRINE_FIXTURE_BASE_URL;

test('log viewer bounds rows and UTF-8 text, snapshots while paused, and tries again only while it follows', async ({ page }) => {
  await page.addInitScript(() => {
    window.logStreams = [];
    window.EventSource = class {
      constructor(url) { this.url = url; window.logStreams.push(this); this.listeners = {}; }
      addEventListener(name, fn) { this.listeners[name] = fn; }
      close() { this.closed = true; }
    };
  });
  await page.goto(new URL('/containers/grafana', base).href);
  const send = (stream, texts) => page.evaluate(([stream, texts]) => window.logStreams[stream].onmessage({ data: JSON.stringify({ lines: texts.map(text => [0, '', text, false]) }) }), [stream, texts]);
  await send(0, Array.from({ length: 5001 }, (_, i) => `line ${i}`));
  await expect(page.locator('#log-container .log-line')).toHaveCount(5000);
  await expect(page.locator('#log-container .log-line').first()).toHaveText('line 1');
  await page.locator('#log-filter').fill('line 5000');
  await expect(page.locator('#log-container .log-line').last()).toBeVisible();
  await send(0, ['other']);
  await expect(page.locator('#log-container .log-line').last()).toBeHidden();
  await page.locator('#log-filter').fill('');
  await page.getByRole('button', { name: 'Options' }).click();
  await page.getByRole('button', { name: 'Clear', exact: true }).click();
  for (const letter of ['é', 'ç']) await send(0, [letter.repeat(600000)]);
  await expect(page.locator('#log-container .log-line')).toHaveCount(1);
  await expect(page.locator('#log-retention')).toBeVisible();

  const follow = page.locator('#follow-toggle');
  const status = page.locator('#log-status');
  const connection = () => page.evaluate(() => window.logStreams.map(s => ({ url: s.url, closed: !!s.closed })));
  await follow.uncheck();
  await expect(status).toContainText('paused');
  expect(await connection()).toEqual([{ url: expect.stringContaining('follow=1'), closed: true }]);
  await page.getByRole('button', { name: 'Reload', exact: true }).click();
  await page.locator('#tail-select').selectOption('500');
  expect((await connection()).map(s => s.url.split('?')[1])).toEqual(['tail=100&follow=1', 'tail=100&follow=0', 'tail=500&follow=0']);
  await page.evaluate(() => {
    window.logStreams[1].listeners['stream-error'](); // stale request must not update current state
    window.logStreams[2].listeners.done();
  });
  await expect(status).toHaveText('');
  await expect(follow).not.toBeChecked();
  await follow.check();
  await page.evaluate(() => window.logStreams[3].onerror());
  await expect(status).toHaveText('reconnecting');
  expect((await connection()).every(s => s.closed)).toBe(true);
  await expect.poll(async () => (await connection()).length).toBe(5);
  await follow.uncheck();
  await page.getByRole('button', { name: 'Reload', exact: true }).click();
  await page.evaluate(() => window.logStreams[5].onerror());
  await expect(status).toHaveText('not connected');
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
  await expect(empty).toHaveText('No lines yet');
  await page.evaluate(() => window.logStreams[0].listeners.done());
  await expect(empty).toHaveText('No lines');
  await page.getByRole('button', { name: 'Options' }).click();
  await page.getByRole('button', { name: 'Reload', exact: true }).click();
  await page.evaluate(() => window.logStreams[1].listeners['stream-error']());
  await expect(empty).toBeHidden();
  await page.getByRole('button', { name: 'Reload', exact: true }).click();
  await page.evaluate(() => { window.logStreams[2].onopen(); window.logStreams[2].onmessage({ data: '{"lines":[[0,"","<b>hello</b>",false]]}' }); });
  await expect(page.locator('#log-container .log-line')).toHaveText('<b>hello</b>');
  await expect(empty).toBeHidden();
});
