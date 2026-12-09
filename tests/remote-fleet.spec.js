const {test, expect} = require('@playwright/test');
const {execFileSync} = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');

// Actual authenticated Go handler output; interception supplies synthetic pages,
// not an agent, engine, or production enrollment/transport qualification.
test('three-host keyboard navigation isolates unavailable, empty and populated inventory', async ({browser}) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'brine-fleet-'));
  const context = await browser.newContext({javaScriptEnabled: false, viewport: {width: 320, height: 640}});
  try {
    const fixtures = {};
    for (const state of ['index', 'unavailable', 'empty', 'populated']) {
      const file = path.join(dir, `${state}.html`);
      execFileSync('go', ['test', './internal/remoteui', '-run', '^TestFleetBrowserFixture$', '-count=1'], {
        env: {...process.env, BRINE_FLEET_FIXTURE: file, BRINE_FLEET_STATE: state},
      });
      fixtures[state] = fs.readFileSync(file, 'utf8');
    }
    const requests = [];
    await context.route('http://fleet.test/**', async route => {
      const request = route.request();
      const url = new URL(request.url());
      requests.push([request.method(), url.pathname + url.search]);
      if (url.pathname === '/remote' && !url.search) {
        return route.fulfill({status: 200, contentType: 'text/html', body: fixtures.index});
      }
      const state = new Map([
        ['fleet-unavailable', 'unavailable'], ['fleet-empty', 'empty'], ['fleet-populated', 'populated'],
      ]).get(url.searchParams.get('host'));
      if (request.method() !== 'GET' || url.pathname !== '/remote/inventory' || !state) {
        throw new Error('Unexpected fleet request');
      }
      return route.fulfill({status: state === 'unavailable' ? 503 : 200, contentType: 'text/html', body: fixtures[state]});
    });
    const page = await context.newPage();
    await page.goto('http://fleet.test/remote');
    await expect(page.getByRole('link', {name: 'Brine dashboard'})).toHaveAttribute('href', '/');
    await expect(page.getByText('Enrollment state:', {exact: false})).toHaveCount(3);
    for (const [state, name] of [['unavailable', 'Unavailable'], ['empty', 'Empty'], ['populated', 'Populated']]) {
      const link = page.getByRole('link', {name: `Dill inventory on ${name}, target fleet-${state}`, exact: true});
      await expect(link).toBeVisible();
      await link.focus();
      await expect(link).toBeFocused();
      const response = page.waitForResponse(`http://fleet.test/remote/inventory?host=fleet-${state}`);
      await link.press('Enter');
      expect((await response).status()).toBe(state === 'unavailable' ? 503 : 200);
      const empty = page.getByText('Verified inventory returned no Dill-managed containers.', {exact: true});
      if (state === 'unavailable') {
        await expect(page.getByRole('alert')).toContainText('The container list is unknown');
        await expect(empty).toHaveCount(0);
        await expect(page.getByText('synthetic-app', {exact: false})).toHaveCount(0);
      } else if (state === 'empty') {
        await expect(empty).toBeVisible();
        await expect(page.getByRole('alert')).toHaveCount(0);
        await expect(page.getByText('synthetic-app', {exact: false})).toHaveCount(0);
      } else {
        await expect(page.getByText('synthetic-app', {exact: false})).toBeVisible();
        await expect(empty).toHaveCount(0);
        await expect(page.getByRole('alert')).toHaveCount(0);
      }
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
      const allHosts = page.getByRole('link', {name: 'All hosts', exact: true});
      await allHosts.focus();
      await allHosts.press('Enter');
      await expect(page.getByRole('heading', {name: 'Remote hosts', exact: true})).toBeVisible();
    }
    expect(requests).toEqual([
      ['GET', '/remote'],
      ['GET', '/remote/inventory?host=fleet-unavailable'], ['GET', '/remote'],
      ['GET', '/remote/inventory?host=fleet-empty'], ['GET', '/remote'],
      ['GET', '/remote/inventory?host=fleet-populated'], ['GET', '/remote'],
    ]);
  } finally {
    await context.close();
    fs.rmSync(dir, {recursive: true, force: true});
  }
});
