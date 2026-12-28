// The Output of a deploy, as its lines arrive. The host's answers are scripted here and the output
// is streamed by the test; the page script is real.
const { test, expect } = require('@playwright/test');
const { record } = require('./host-parts');
const { stackPath, webStackPath } = require('./helpers/stack.cjs');

const baseURL = process.env.BRINE_FIXTURE_BASE_URL;
test.skip(!baseURL, 'Set BRINE_FIXTURE_BASE_URL to run populated fixture checks');

const running = record('running', 'Deploying')
  .replace('<div data-host-lines>', '<div data-host-lines><button type="button" class="ui-opens" aria-expanded="false" aria-controls="output">Output</button>')
  .replace('<pre data-host-log>', '<pre class="ui-log" id="output" data-host-log tabindex="0" aria-label="Output" hidden>')
  .replace('data-words="Deploying"', `data-words="Deploying" hx-get="${webStackPath('observability')}/host/status" hx-trigger="brine:ask" hx-swap="outerHTML"`);

// open draws a running record and opens its Output, whose stream the test then writes.
async function open(page) {
  await page.addInitScript(() => {
    const real = window.fetch;
    window.fetch = (url, options) => String(url).includes('/host/output')
      ? Promise.resolve(new Response(new ReadableStream({ start: stream => { window.output = stream; } })))
      : real(url, options);
  });
  await page.route(`**${webStackPath('observability')}/host/status**`, route => route.fulfill({ contentType: 'text/html', body: running }));
  await page.goto(new URL(stackPath('observability'), baseURL).href);
  await page.evaluate(html => {
    const slot = document.getElementById('stack-deploy');
    slot.innerHTML = html;
    htmx.process(slot);
  }, running);
  await page.locator('[data-host-record] .stack-record-more').evaluate(more => { more.hidden = false; });
  await page.locator('[data-host-lines] > .ui-opens').click();
  const log = page.locator('[data-host-log]');
  await log.evaluate(element => { element.style.cssText = 'height: 40px; overflow: auto; display: block'; });
  return log;
}
const write = (page, text) => page.evaluate(chunk => window.output.enqueue(new TextEncoder().encode(chunk)), text);
const chunk = n => Array.from({ length: 10 }, (_, i) => `step ${n} line ${i}\n`).join('');
const atEnd = log => log.evaluate(element => element.scrollHeight - element.clientHeight - element.scrollTop < 2);

test('each part of the output is written once, and the end stays in view', async ({ page }) => {
  const log = await open(page);
  await log.evaluate(element => {
    window.written = 0;
    new MutationObserver(records => {
      for (const record of records) for (const node of record.addedNodes) window.written += node.textContent.length;
    }).observe(element, { childList: true });
  });
  let all = '';
  for (let n = 0; n < 20; n++) {
    all += chunk(n);
    await write(page, chunk(n));
    await expect(log).toContainText(`step ${n} line 9`);
  }
  expect(await log.evaluate(element => element.textContent)).toBe(all);
  expect(await page.evaluate(() => window.written)).toBe(all.length);
  await expect.poll(() => atEnd(log)).toBe(true);
});

test('a record that is drawn again gets the whole output, and then what follows', async ({ page }) => {
  const log = await open(page);
  await write(page, chunk(1));
  await expect(log).toContainText('step 1 line 9');
  const before = await log.elementHandle();
  await page.evaluate(() => htmx.trigger(document.querySelector('[data-host-record]'), 'brine:ask'));
  await expect.poll(() => before.evaluate(element => element.isConnected)).toBe(false);
  await expect.poll(() => log.evaluate(element => element.textContent)).toBe(chunk(1));
  await write(page, chunk(2));
  await expect.poll(() => log.evaluate(element => element.textContent)).toBe(chunk(1) + chunk(2));
});

test('an output that breaks off is replaced by saying it could not be read', async ({ page }) => {
  const log = await open(page);
  await write(page, chunk(1));
  await expect(log).toContainText('step 1 line 9');
  await page.evaluate(() => window.output.error(new Error('lost')));
  await expect.poll(() => log.evaluate(element => element.textContent)).toBe('The output could not be read.');
});
