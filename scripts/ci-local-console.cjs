// Console qualification on the disposable Linux CI daemon only.
'use strict';
const { execFileSync } = require('node:child_process');
const assert = require('node:assert/strict');
const net = require('node:net');
const { chromium, expect } = require('@playwright/test');
const stateMarker = require('./ci-state-marker.cjs');

const docker = (...args) => execFileSync('docker', args, { encoding: 'utf8', timeout: 45000 }).trim();

async function loopbackPort() {
  const s = net.createServer();
  await new Promise((resolve, reject) => s.once('error', reject).listen(0, '127.0.0.1', resolve));
  const { port } = s.address();
  await new Promise((resolve, reject) => s.close(err => err ? reject(err) : resolve()));
  return port;
}

async function main() {
  assert.equal(process.platform, 'linux');
  assert.ok(process.env.BRINE_DISPOSABLE_ENGINE === 'yes' || process.env.GITHUB_ACTIONS === 'true');
  assert.ok(!process.env.DOCKER_HOST && !process.env.DOCKER_CONTEXT);
  assert.equal(docker('context', 'show'), 'default');
  assert.equal(docker('context', 'inspect', 'default', '--format', '{{.Endpoints.docker.Host}}'), 'unix:///var/run/docker.sock');
  const removeMarker = stateMarker(docker);
  let target, privileged, brine, browser;
  try {
    const base = `http://127.0.0.1:${await loopbackPort()}`;
    const fixture = (...flags) => docker('run', '-d', '--network', 'none', ...flags, 'busybox:1.37.0', 'sleep', '180');
    target = fixture('--label', 'dill.stack=synthetic-console');
    privileged = fixture('--privileged');
    brine = docker('run', '-d', '-p', `${new URL(base).host}:8080`, '-v', '/var/run/docker.sock:/var/run/docker.sock', '--tmpfs', '/data:mode=0700',
      'brine:ci', '--bind', '0.0.0.0', '--console',
      '--auth-user', 'operator', '--auth-password', 'synthetic-browser-only', '--api-token', 'synthetic-api-only');
    await expect.poll(async () => {
      try { return (await fetch(`${base}/api/health`, { signal: AbortSignal.timeout(2000) })).status; } catch { return 0; }
    }, { timeout: 15000 }).toBe(200);
    browser = await chromium.launch();
    const page = await browser.newPage({ viewport: { width: 390, height: 850 } });
    await page.goto(`${base}/login`);
    await page.locator('[name="user"]').fill('operator');
    await page.locator('[name="password"]').fill('synthetic-browser-only');
    await page.getByRole('button', { name: /sign in/i }).click();
    await expect(page).not.toHaveURL(/\/login/);

    await page.goto(`${base}/containers/${privileged}`);
    const rejected = await page.evaluate(async id => {
      const path = `/web/containers/${id}/console`;
      const csrf = document.querySelector('meta[name="csrf-token"]').content;
      const launch = await fetch(path, { method: 'POST', headers: { 'X-CSRF-Token': csrf } });
      if (!launch.ok) throw new Error('Unexpected launch response');
      const { ticket } = await launch.json();
      const url = new URL(path, location.origin);
      url.protocol = 'ws:';
      return new Promise((resolve, reject) => {
        const ws = new WebSocket(url, ['brine-console.v1', `ticket.${ticket}`]);
        const timeout = setTimeout(() => { ws.close(); reject(new Error('Expected a bounded denial')); }, 10000);
        let receivedFrames = 0;
        ws.onmessage = () => receivedFrames++;
        ws.onclose = e => { clearTimeout(timeout); resolve({ code: e.code, reason: e.reason, receivedFrames }); };
      });
    }, privileged);
    assert.deepEqual(rejected, { code: 1008, reason: 'No console: the container is privileged.', receivedFrames: 0 });

    await page.goto(`${base}/containers/${target}`);
    let launches = 0;
    page.on('request', r => { if (r.method() === 'POST' && new URL(r.url()).pathname.endsWith('/console')) launches++; });
    const open = page.getByRole('button', { name: 'Console', exact: true });
    await open.click();
    const dialog = page.getByRole('dialog', { name: /^Console:/ });
    await expect(dialog.getByText('Closing the console does not stop commands already running.', { exact: false })).toBeVisible();
    assert.equal(launches, 0, 'opening the review must not launch an exec');
    await dialog.getByRole('button', { name: 'Start console' }).click();
    await expect(dialog.getByRole('status')).toContainText('Console connected.', { timeout: 15000 });
    await expect(dialog.locator('.xterm-helper-textarea')).toBeFocused();
    await page.keyboard.type("printf 'brine-%s-%s\\n' console verified");
    await page.keyboard.press('Enter');
    await expect(dialog.locator('.xterm-rows')).toContainText('brine-console-verified');
    // The shell's size is the terminal's, and follows the browser's.
    const shellSize = async marker => {
      await page.keyboard.type(`echo ${marker} $(stty size)`);
      await page.keyboard.press('Enter');
      const pattern = new RegExp(`${marker} (\\d+) (\\d+)`);
      await expect(dialog.locator('.xterm-rows')).toContainText(pattern);
      const [, rows, columns] = (await dialog.locator('.xterm-rows').innerText()).match(pattern);
      return { rows: Number(rows), columns: Number(columns) };
    };
    const narrow = await shellSize('narrow');
    assert.equal(narrow.rows, await dialog.locator('.xterm-rows > div').count());
    const width = () => dialog.locator('.xterm-screen').evaluate(e => e.offsetWidth);
    const before = await width();
    await page.setViewportSize({ width: 1280, height: 900 });
    await expect.poll(width).toBeGreaterThan(before);
    const wide = await shellSize('wide');
    assert.ok(wide.columns > narrow.columns && wide.columns >= 80, `columns ${narrow.columns} -> ${wide.columns}`);
    assert.equal(wide.rows, await dialog.locator('.xterm-rows > div').count());
    assert.ok(await dialog.locator('[data-console-terminal]').evaluate(e => e.scrollWidth <= e.clientWidth), 'a wide terminal scrolls sideways');
    assert.equal(launches, 1);
    await dialog.getByRole('button', { name: 'Close console' }).click();
    await expect(dialog).toBeHidden();
    await expect(open).toBeFocused();
    await expect(page.locator('[data-console-terminal] .xterm')).toHaveCount(0);
    assert.equal(docker('inspect', '--format', '{{.State.Status}}', target), 'running');
    console.log(`Packaged local console: privileged target denied with its reason; explicitly reviewed login-bound Docker attachment accepted keyboard input, returned actual shell output, followed the browser's size (${narrow.columns}x${narrow.rows} at 390 px, ${wide.columns}x${wide.rows} at 1280 px) and cleared the terminal on close.`);
  } finally {
    const errors = [];
    const clean = async action => { try { await action(); } catch (err) { errors.push(err); } };
    if (browser) await clean(() => browser.close());
    for (const cid of [brine, privileged, target]) if (cid) await clean(() => docker('rm', '-fv', cid));
    await clean(removeMarker);
    if (errors.length) throw new AggregateError(errors, 'failed to clean up console fixtures');
  }
}

main().catch(err => { console.error(err.message); process.exitCode = 1; });
