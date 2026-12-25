// Real Docker/Chromium qualification. Run only on the disposable Linux CI runner.
'use strict';
const { execFileSync } = require('node:child_process');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { chromium, expect } = require('@playwright/test');

const docker = (...args) => execFileSync('docker', args, { encoding: 'utf8', timeout: 30000 }).trim();

async function main() {
  assert.equal(process.platform, 'linux');
  assert.ok(process.env.BRINE_DISPOSABLE_ENGINE === 'yes' || process.env.GITHUB_ACTIONS === 'true');
  assert.equal(docker('context', 'show'), 'default');
  assert.equal(docker('context', 'inspect', 'default', '--format', '{{.Endpoints.docker.Host}}'), 'unix:///var/run/docker.sock');
  assert.ok(!process.env.DOCKER_HOST && !process.env.DOCKER_CONTEXT, 'engine overrides are not allowed');
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'brine-attachments-ci-'));
  const name = path.basename(root).toLowerCase();
  let network, volume, unusedNetwork, unusedVolume, target, brine, browser;
  try {
    network = docker('network', 'create', '--internal', name);
    volume = docker('volume', 'create', name);
    const unused = `${name}-unused`;
    unusedNetwork = docker('network', 'create', '--internal', unused);
    unusedVolume = docker('volume', 'create', unused);
    target = docker('run', '-d', '--name', name, '--network', name, '--no-healthcheck',
      '--mount', `type=volume,source=${volume},target=/fixture-volume,readonly`,
      '--mount', `type=bind,source=${root},target=/fixture-bind`,
      '--entrypoint', '/bin/sh', 'brine:ci', '-c', 'printf "synthetic attachment log\\n"; exec sleep 180');
    const inspection = JSON.parse(docker('inspect', target))[0];
    const address = inspection.NetworkSettings.Networks[name].IPAddress;
    assert.ok(address, 'fixture must have a reported IPv4 address');
    brine = docker('run', '-d', '-p', '127.0.0.1::8080',
      '-v', '/var/run/docker.sock:/var/run/docker.sock', 'brine:ci',
      '--bind', '0.0.0.0', '--auth-user', 'operator',
      '--auth-password', 'synthetic-browser-only', '--api-token', 'synthetic-api-only');
    const host = docker('port', brine, '8080/tcp');
    assert.match(host, /^127\.0\.0\.1:\d+$/);
    const base = `http://${host}`;
    await expect.poll(async () => {
      try { return (await fetch(`${base}/api/health`)).status; } catch { return 0; }
    }, { timeout: 15000 }).toBe(200);
    browser = await chromium.launch();
    const page = await browser.newPage({ viewport: { width: 390, height: 850 } });
    const detail = `/containers/${target}`;
    await page.goto(`${base}${detail}`);
    await expect(page).toHaveURL(/\/login(?:\?|$)/);
    await page.locator('[name="user"]').fill('operator');
    await page.locator('[name="password"]').fill('synthetic-browser-only');
    await page.getByRole('button', { name: /sign in/i }).click();
    await page.goto(`${base}${detail}`);
    const networks = page.getByRole('region', { name: 'Network attachments' });
    const mounts = page.getByRole('region', { name: 'Mount attachments' });
    await expect(networks).toContainText(`${name} · IPv4 ${address}`);
    await expect(mounts).toContainText(`/fixture-volume · volume · ${volume} · Read-only`);
    await expect(mounts).toContainText('/fixture-bind · bind · Read/write');
    await expect(mounts).not.toContainText(root);
    await expect(page.locator('#log-container')).toContainText('synthetic attachment log');
    await page.locator('#follow-toggle').uncheck();
    await page.getByRole('button', { name: 'reload', exact: true }).click();
    await expect(page.locator('#log-status')).toHaveText('snapshot loaded');
    await expect(page.locator('#log-container')).toContainText('synthetic attachment log');
    await expect(page.locator('#follow-toggle')).not.toBeChecked();
    console.log('Packaged local logs: a paused browser loaded a completed non-follow Docker snapshot.');
    const metrics = page.getByRole('region', { name: 'Live resource usage' });
    await metrics.getByRole('button', { name: 'Refresh metrics' }).click();
    const value = label => metrics.getByText(label, { exact: true }).locator('..').locator('dd');
    await expect(value('CPU')).toHaveText(/^\d+\.\d{2}%$/, { timeout: 15000 });
    await expect(value('Memory used')).toHaveText(/^(\d+ B|\d+(\.\d+)? [KMGT]B \(\d+ B\))$/);
    await expect(value('Memory limit')).toHaveText(/^(\d+ B|\d+(\.\d+)? [KMGT]B \(\d+ B\))$/);
    await expect(value('Network received (total)')).toHaveText(/^(\d+ B|\d+(\.\d+)? [KMGT]B \(\d+ B\))$/);
    await expect(value('Network sent (total)')).toHaveText(/^(\d+ B|\d+(\.\d+)? [KMGT]B \(\d+ B\))$/);
    await expect(value('Restarts')).toHaveText('0');
    await expect(value('Health')).toHaveText('Not configured');
    console.log('Packaged local live metrics: real Docker CPU, memory, network counters, restart count and health configuration rendered in Chromium.');
    await page.goto(`${base}/resources`);
    const networkTable = page.getByRole('table', { name: 'Networks' });
    const volumeTable = page.getByRole('table', { name: 'Volumes' });
    for (const table of [networkTable, volumeTable]) {
      // Select by resource identity, not the container name appearing under multiple mounts.
      const header = table === networkTable
        ? page.getByRole('rowheader').filter({ has: page.getByText(name, { exact: true }) })
        : page.getByRole('rowheader', { name, exact: true });
      const attached = table.getByRole('row').filter({ has: header });
      await expect(attached.locator('td').nth(table === networkTable ? 2 : 1)).toHaveText(name);
      await expect(attached).toContainText('Not flagged');
      await expect(table.getByRole('row').filter({ hasText: unused })).toContainText('Unused candidate');
    }
    // Only a network that nothing uses can be removed.
    const removes = page.getByRole('button', { name: /prune|remove|delete/i });
    await expect(removes).toHaveCount(1);
    await expect(removes).toHaveAccessibleName(`Remove network ${unused}`);
    console.log('Packaged resource inventory: real attached network and volume distinguished from separate engine-reported unused candidates.');
    assert.equal(docker('inspect', '--format', '{{.State.Status}}', target), 'running');
    console.log('Packaged Docker inspection: authenticated browser showed network/IP, mount details and live logs; host bind source was not shown and the fixture remained running.');
  } finally {
    const errors = [];
    const clean = async action => { try { await action(); } catch (err) { errors.push(err); } };
    if (browser) await clean(() => browser.close());
    if (brine) await clean(() => docker('rm', '-fv', brine));
    if (target) await clean(() => docker('rm', '-fv', target));
    if (volume) await clean(() => docker('volume', 'rm', volume));
    if (unusedVolume) await clean(() => docker('volume', 'rm', unusedVolume));
    if (network) await clean(() => docker('network', 'rm', network));
    if (unusedNetwork) await clean(() => docker('network', 'rm', unusedNetwork));
    fs.rmSync(root, { recursive: true, force: true });
    if (errors.length) throw new AggregateError(errors, 'failed to clean up attachment fixtures');
  }
}

main().catch(err => { console.error(err); process.exitCode = 1; });
