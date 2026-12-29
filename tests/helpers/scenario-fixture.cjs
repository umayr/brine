// Starts disposable synthetic fixtures with an inventory scenario (see cmd/brine-fixture
// --scenario). Each fixture is read-only, binds loopback only and is stopped with its group.
const { spawn, execFileSync } = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { test } = require('@playwright/test');

const root = path.resolve(__dirname, '../..');

async function waitFor(url, child) {
  const deadline = Date.now() + 60000;
  while (Date.now() < deadline) {
    if (child.exitCode !== null) throw new Error(`fixture for ${url} exited with ${child.exitCode}`);
    try {
      if ((await fetch(url)).ok) return;
    } catch (_) { /* not listening yet */ }
    await new Promise(resolve => setTimeout(resolve, 150));
  }
  throw new Error(`fixture ${url} did not start`);
}

// scenarios: { name: port }. Resolves to { urls: { name: base }, stop() }. It is
// for beforeAll, and gives the hook time to build with an empty Go cache.
async function startScenarios(scenarios) {
  test.setTimeout(180000);
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'brine-scenarios-'));
  const bin = path.join(dir, 'fixture');
  execFileSync('go', ['build', '-o', bin, './cmd/brine-fixture'], { cwd: root, stdio: 'inherit' });
  const children = [];
  const urls = {};
  for (const [name, port] of Object.entries(scenarios)) {
    const args = ['--port', String(port), ...(name === 'default' ? [] : ['--scenario', name])];
    const child = spawn(bin, args, { cwd: root, stdio: 'ignore' });
    children.push(child);
    urls[name] = `http://127.0.0.1:${port}`;
  }
  try {
    await Promise.all(children.map((child, i) => waitFor(Object.values(urls)[i] + '/', child)));
  } catch (error) {
    children.forEach(child => child.kill('SIGTERM'));
    throw error;
  }
  return {
    urls,
    stop() {
      children.forEach(child => child.kill('SIGTERM'));
      fs.rmSync(dir, { recursive: true, force: true });
    },
  };
}

module.exports = { startScenarios };
