const assert = require('node:assert/strict');
const fs = require('node:fs');
const { execFileSync, spawnSync } = require('node:child_process');
const { createHash } = require('node:crypto');
const { isIPv4 } = require('node:net');
const { setTimeout: delay } = require('node:timers/promises');
const { chromium } = require('playwright');

const base = process.env.PILOT_BRINE_URL;
const managedStopPhase = process.argv[2]?.startsWith('--managed-stop-') ? process.argv[2] : '';
const managedStopLoss = managedStopPhase.includes('-loss-');
let managedStopStep = 'start';
const stopStep = label => { managedStopStep = label; };
const name = `${process.env.PILOT_RESOURCE_PREFIX}-${managedStopLoss ? 'stop-loss' : 'manual'}`;
const api = { Authorization: `Bearer ${process.env.BRINE_API_TOKEN}` };
const schema = fs.readFileSync(process.env.PILOT_SCHEMA, 'utf8');
const project = marker => `amends "dill.pkl"
config {
  name = "${name}"
  engine = "docker"
  services {
    ["web"] {
      image = "${managedStopPhase ? process.env.PILOT_STOP_IMAGE : 'docker.io/library/alpine:3.22'}"
      command = List("sh", "-c", "echo ${marker}; sleep 600")
    }
  }
}
`;

function docker(...args) {
  const endpoint = managedStopPhase ? ['--config', `${process.env.PILOT_NATIVE_HOME}/docker`, '--host', 'unix:///var/run/docker.sock'] : ['--context', 'default'];
  return execFileSync('docker', [...endpoint, ...args], { encoding: 'utf8' }).trim();
}

const pairOnly = process.argv[2] === '--pair-only';
const afterRemoval = process.argv[2] === '--after-removal-restart';
const agentOffline = process.argv[2] === '--while-agent-offline';
const afterRestart = process.argv[2] === '--after-restart' || afterRemoval;
const checkpoint = process.env.PILOT_CHECKPOINT;
const preparedPhase = process.argv[2]?.startsWith('--prepared-') ? process.argv[2] : '';
const metricsPilot = process.env.PILOT_METRICS === 'true';
if (metricsPilot) {
  assert.ok(process.env.GITHUB_ACTIONS === 'true' && process.env.RUNNER_ENVIRONMENT === 'github-hosted');
  assert.equal(process.env.PILOT_CANDIDATE, 'true');
  assert.notEqual(process.env.PILOT_PREPARED, 'true');
  assert.match(name, /^brine-pilot-[a-f0-9]{12}-manual$/);
}
// The service must stay running: Dill's `up` waits until it times out for a
// container that exits before its first readiness check.
const preparedProject = image => `amends "dill.pkl"
config {
  name = "${name}"
  engine = "docker"
  services { ["web"] { image = "${image}"; pullPolicy = "never"; command = List("sleep", "3600") } }
}
`;

async function run() {
  if (preparedPhase) {
    assert.ok(process.env.PILOT_PREPARED === 'true' && process.env.PILOT_CANDIDATE === 'true');
    assert.match(name, /^brine-pilot-[a-f0-9]{12}-manual$/);
    for (const image of [process.env.PILOT_OLD_IMAGE, process.env.PILOT_NEW_IMAGE]) assert.match(image, /^docker\.io\/library\/alpine@sha256:[a-f0-9]{64}$/);
    if (preparedPhase === '--prepared-seed') await createWorkspace(preparedProject(process.env.PILOT_OLD_IMAGE));
  } else if (managedStopPhase) {
    assert.equal(process.env.PILOT_STOP, 'true');
    assert.equal(process.env.PILOT_CANDIDATE, 'true');
    assert.notEqual(process.env.PILOT_PREPARED, 'true');
    assert.notEqual(process.env.PILOT_METRICS, 'true');
    assert.match(process.env.PILOT_STOP_IMAGE, /^docker\.io\/library\/alpine@sha256:[a-f0-9]{64}$/);
    if (managedStopPhase.endsWith('-seed')) await createWorkspace(project('managed-stop'));
  } else if (!afterRestart && !pairOnly && !agentOffline) await createWorkspace(project('pilot-v1'));
  const browser = await chromium.launch();
  try {
    await exercise(await browser.newPage());
  } finally {
    await browser.close();
  }
}

async function createWorkspace(pkl) {
  const created = await fetch(`${base}/api/stacks/`, {
    method: 'POST', headers: { ...api, 'Content-Type': 'application/json' },
    body: JSON.stringify({ name, pkl_content: pkl }),
  });
  assert.ok(created.ok, `create fixture workspace: HTTP ${created.status}`);
  const added = await fetch(`${base}/api/stacks/${name}/files/dill.pkl`, {
    method: 'PUT', headers: { ...api, 'Content-Type': 'application/json' },
    body: JSON.stringify({ content: schema }),
  });
  assert.equal(added.status, 204, 'add released schema to fixture workspace');
}

async function exercise(page) {
  {
    page.setDefaultTimeout(25_000);
    await page.goto(`${base}/remote`);
    await page.locator('#user').fill('admin');
    await page.locator('#password').fill(process.env.BRINE_AUTH_PASSWORD);
    await page.locator('form[action="/login"] button').click();
    if (!afterRestart && !agentOffline && (process.env.PILOT_CANDIDATE !== 'true' || pairOnly)) {
      await page.getByLabel('Target ID').fill('released-pilot');
      await page.getByLabel('Private IP and port').fill(process.env.PILOT_AGENT_ADDR);
      await page.getByLabel('Pairing bundle').fill(fs.readFileSync(process.env.PILOT_PAIRING, 'utf8'));
      await page.getByRole('button', { name: 'Pair HTTPS target' }).click();
    }
    const deploy = page.getByRole('link', { name: 'Deploy a project' });
    await deploy.waitFor();
    const deployURL = new URL(await deploy.getAttribute('href'), base).href;
    if (pairOnly) {console.log('Authenticated Chromium paired released native Dill agent');return;}
    if (agentOffline) {
      const original = JSON.parse(fs.readFileSync(checkpoint, 'utf8'));
      if (metricsPilot) await verifyMetrics(page, original.container, original.network, 'outage');
      assert.equal(original.receipt, null, 'operator must not have verified an outcome before outage');
      const expected = new URL(original.statusURL);
      assert.equal(expected.origin, new URL(base).origin);
      assert.equal(expected.pathname, '/remote/deployment');
      assert.equal(expected.searchParams.get('host'), 'released-pilot');
      assert.match(expected.searchParams.get('id'), /^[a-f0-9]{32}$/);
      let posts = 0;
      page.on('request', r => { if (r.method() === 'POST' && new URL(r.url()).pathname.startsWith('/remote/deployment')) posts++; });
      await page.goto(deployURL);
      const link = page.getByRole('link', {name: `Recover exact request ${expected.searchParams.get('id')}`});
      await link.waitFor();
      assert.equal(new URL(await link.getAttribute('href'), base).href, expected.href);
      const lookup = page.waitForResponse(r => r.url() === expected.href && r.request().isNavigationRequest());
      await link.click();
      assert.equal((await lookup).request().method(), 'GET');
      await page.getByText(/Status unavailable.*does not mean the deployment had no effect/).waitFor();
      assert.equal(await page.getByText(/State succeeded|State failed/).count(), 0);
      assert.equal(await page.locator('form[action="/remote/deployment/create"]').count(), 0);
      assert.equal(posts, 0, 'outage observation submitted a deployment request');
      assert.equal(docker('inspect', '--format', '{{.Id}} {{.State.Running}}', original.container), original.container + ' true');
      assert.equal(docker('network', 'inspect', '--format', '{{.Id}}', name), original.network);
      console.log('Agent outage: unresolved exact request remained visible, status was unavailable, and no deployment POST was made.');
      return;
    }
    if (!afterRestart) console.log('Authenticated Chromium using enrolled released native Dill agent');

    async function clickPilotStep(button, step, options) {
      try {
        await button.click(options);
      } catch (error) {
        if (preparedPhase) console.error(`Prepared pilot ${preparedPhase}: failed to click ${step}`);
        throw error;
      }
    }
    if (preparedPhase) {
      // Status only: no response bodies, URLs, headers or form data in CI logs.
      const forms = new Map([
        ['/remote/deployment/review', 'review'], ['/remote/deployment/stage', 'stage'],
        ['/remote/deployment/create', 'create'], ['/remote/deployment/recover', 'recover'],
        ['/remote/deployment/prepare', 'prepare'], ['/remote/deployment/apply-prepared', 'apply-prepared'],
      ]);
      page.on('response', response => {
        if (response.request().method() !== 'POST') return;
        const url = new URL(response.url());
        const form = forms.get(url.pathname);
        if (url.origin === new URL(base).origin && form) console.log(`Prepared pilot ${preparedPhase}: ${form} returned HTTP ${response.status()}`);
      });
    }

    async function recoverManual() {
      if (process.env.PILOT_CANDIDATE !== 'true') return;
      await page.locator('form[action="/remote/deployment/recover"] input[type=checkbox]').check();
      await clickPilotStep(page.getByRole('button', {name:'Check and fence request'}), 'check and fence');
      await page.getByText(/State succeeded · Effects complete/).waitFor();
      assert.equal(await page.locator('form[action="/remote/deployment/recover"]').count(), 0);
    }

    async function confirm(label, interrupt = false, deferStatus = false) {
      const link = page.getByRole('link', { name: 'Open status link' });
      const statusURL = new URL(await link.getAttribute('href'), base).href;
      const form = page.locator('form[action="/remote/deployment/create"]');
      const confirmation = form.getByRole('checkbox');
      await confirmation.check();
      const button = form.getByRole('button', { name: label, exact:true });
      if (interrupt) {
        const path = '**/remote/deployment/create';
        let submissions = 0;
        await page.route(path, async route => {
          submissions++;
          try {
            // Let the one server request complete; hide its response from Chromium.
            await route.fetch({ maxRetries: 0 });
          } finally {
            await route.abort('connectionclosed');
          }
        });
        await Promise.all([
          page.waitForEvent('requestfailed', request => request.method() === 'POST' && request.url().endsWith('/remote/deployment/create')),
          button.click({ noWaitAfter: true }),
        ]);
        assert.equal(submissions, 1);
        await page.unroute(path);
      } else {
        if (preparedPhase === '--prepared-seed') {
          assert.equal(await confirmation.inputValue(), 'create', 'prepared seed must review an ordinary create');
          assert.equal(await button.count(), 1, 'reviewed ordinary create button missing');
          const isCreate = request => request.method() === 'POST' && request.isNavigationRequest() &&
            new URL(request.url()).origin === new URL(base).origin && new URL(request.url()).pathname === '/remote/deployment/create';
          let submissions = 0;
          const sent = request => {
            if (!isCreate(request)) return;
            submissions++;
            console.log('Prepared seed: browser sent reviewed create POST.');
          };
          page.on('request', sent);
          try {
            // The 25s actionability limit is not the server execution limit.
            // Arm the response wait before the one click; never submit again.
            const [response] = await Promise.all([
              page.waitForResponse(r => isCreate(r.request()), {timeout:365_000}),
              clickPilotStep(button, label, {noWaitAfter:true}),
            ]);
            assert.equal(response.status(), 200, 'prepared seed create did not return status page');
            await page.getByText(/State succeeded · Effects complete/).waitFor();
            assert.equal(submissions, 1, 'expected exactly one reviewed create POST');
          } finally {
            page.off('request', sent);
          }
        } else {
          await clickPilotStep(button, label);
          await page.getByText(/State succeeded · Effects complete/).waitFor();
        }
      }
      if (deferStatus) {
        assert.ok(interrupt, 'only an interrupted response can defer its first lookup');
        return { statusURL, receipt: null };
      }
      const receipt = await status(statusURL);
      console.log(`${label}: exact request status verified by GET${interrupt ? ' after browser-response loss' : ''}`);
      if (!interrupt) await recoverManual();
      return { statusURL, receipt };
    }

    async function status(url) {
      const response = await page.goto(url);
      assert.equal(response.request().method(), 'GET');
      const result = page.getByText(/State succeeded · Effects complete/);
      await result.waitFor();
      return result.textContent();
    }

    async function stagePreview() {
      await page.goto(deployURL);
      await page.getByLabel('Brine project name').fill(name);
      await clickPilotStep(page.getByRole('button', { name: 'Review project files' }), 'review project files');
      await page.getByRole('heading', { name: 'Review captured files' }).waitFor();
      await page.getByLabel('Send these exact files and request a preview').check();
      await clickPilotStep(page.getByRole('button', { name: 'Stage and preview' }), 'stage and preview');
      await page.getByRole('heading', { name: `Deployment preview for ${name}` }).waitFor();
    }
    async function review(label, interrupt, deferStatus) {
      await stagePreview();
      return confirm(label, interrupt, deferStatus);
    }

    if (managedStopPhase) {
      const savedPath = `${checkpoint}.${managedStopLoss ? 'loss' : 'stop'}`;
      const inspect = id => JSON.parse(docker('inspect', id))[0];
      const journal = () => JSON.parse(fs.readFileSync(process.env.PILOT_JOURNAL, 'utf8'));
      const count = id => JSON.parse(fs.readFileSync(process.env.PILOT_STOP_COUNTS, 'utf8'))[id];
      const sentinel = () => docker('inspect', '--format', '{{.Id}} {{.State.Running}} {{.State.StartedAt}}', process.env.PILOT_STOP_SENTINEL);
      if (managedStopPhase.endsWith('-seed')) {
        stopStep('create and settle predecessor');
        await review('Create stack'); // includes explicit predecessor recovery
        const container = inspect(`${name}_web`);
        assert.equal(container.State.Running, true);
        const bridge = docker('network', 'inspect', '--format', '{{.Id}}', name);
        assert.match(container.Id, /^[a-f0-9]{64}$/);
        assert.match(bridge, /^[a-f0-9]{64}$/);
        stopStep('Stop review');
        await page.goto(deployURL);
        const preview = page.locator('form[action="/remote/deployment/stop-preview"]');
        await preview.getByRole('textbox').fill(name);
        await preview.getByRole('button', { name: 'Preview Stop', exact: true }).click();
        const form = page.locator('form[action="/remote/deployment/create"]');
        await form.getByRole('button', { name: 'Stop stack', exact: true }).waitFor();
        const statusURL = new URL(await page.getByRole('link', { name: 'Open status link' }).getAttribute('href'), base);
        const id = statusURL.searchParams.get('id');
        assert.match(id, /^[a-f0-9]{32}$/);
        assert.equal(await form.locator('input[name=id]').inputValue(), id);
        fs.writeFileSync(savedPath, JSON.stringify({ id, statusURL: statusURL.href, container: container.Id, bridge, started: container.State.StartedAt, sentinel: sentinel(), journal: journal().journalId }), { mode: 0o600 });
        let submissions = 0;
        page.on('request', r => { if (r.method() === 'POST' && new URL(r.url()).pathname === '/remote/deployment/create') submissions++; });
        stopStep('single confirmed Stop send');
        await form.getByRole('checkbox').check();
        if (managedStopLoss) {
          fs.writeFileSync(process.env.PILOT_STOP_ARM, container.Id + '\n', { mode: 0o600, flag: 'wx' });
          await form.getByRole('button', { name: 'Stop stack', exact: true }).click({ noWaitAfter: true });
          await page.getByText(/Stop not confirmed.*No retry was sent/).waitFor({ timeout: 45_000 });
          assert.equal(await page.getByText(/State succeeded/).count(), 0);
        } else {
          await page.route('**/remote/deployment/create', async route => {
            try { await route.fetch({ maxRetries: 0, timeout: 365_000 }); }
            finally { await route.abort('connectionclosed'); }
          });
          await Promise.all([
            page.waitForEvent('requestfailed', { predicate: r => r.method() === 'POST' && new URL(r.url()).pathname === '/remote/deployment/create', timeout: 370_000 }),
            form.getByRole('button', { name: 'Stop stack', exact: true }).click({ noWaitAfter: true }),
          ]);
          await page.unroute('**/remote/deployment/create');
          const saved = JSON.parse(fs.readFileSync(savedPath, 'utf8'));
          const row = journal().operations.find(r => r.requestId === id);
          assert.equal(row.stack, name);
          assert.equal(row.action, 'stop');
          assert.equal(row.state, 'succeeded');
          assert.equal(row.effects, 'complete');
          fs.writeFileSync(savedPath, JSON.stringify({ ...saved, journalDigest: createHash('sha256').update(fs.readFileSync(process.env.PILOT_JOURNAL)).digest('hex') }), { mode: 0o600 });
        }
        assert.equal(submissions, 1, 'Stop confirmation was sent more than once');
        assert.equal(inspect(container.Id).State.Running, false);
        assert.equal(docker('network', 'inspect', '--format', '{{.Id}}', name), bridge);
        assert.equal(count(container.Id), 1);
        console.log(`Managed browser Stop: ${managedStopLoss ? 'post-effect executor loss left the reply unconfirmed' : 'committed effect with browser reply deliberately hidden'}; one confirmed send.`);
        return;
      }
      assert.ok(managedStopPhase.endsWith('-restart'));
      stopStep('load checkpoint');
      const saved = JSON.parse(fs.readFileSync(savedPath, 'utf8'));
      assert.equal(journal().journalId, saved.journal, 'original journal identity changed');
      const digest = () => createHash('sha256').update(fs.readFileSync(process.env.PILOT_JOURNAL)).digest('hex');
      const beforeLookup = digest();
      let posts = 0;
      page.on('request', r => { if (r.method() === 'POST' && new URL(r.url()).pathname.startsWith('/remote/deployment')) posts++; });
      stopStep('find original recovery link');
      await page.goto(deployURL);
      const link = page.getByRole('link', { name: `Recover exact request ${saved.id}`, exact: true });
      assert.equal(new URL(await link.getAttribute('href'), base).href, saved.statusURL, 'recovery link is not the saved original status URL');
      stopStep('exact status lookup');
      const response = page.waitForResponse(r => r.url() === saved.statusURL && r.request().isNavigationRequest());
      await link.click();
      assert.equal((await response).request().method(), 'GET', 'status lookup was not GET');
      await page.getByText(managedStopLoss ? /State unknown \u00b7 Effects unknown/ : /State succeeded \u00b7 Effects complete/).waitFor();
      assert.equal(posts, 0, 'status lookup submitted a write');
      stopStep('journal unchanged by lookup');
      assert.equal(digest(), beforeLookup, 'status lookup modified the original journal');
      // Dill reports an unfinished request as unknown when asked, but its file row remains pending.
      const row = journal().operations.find(r => r.requestId === saved.id);
      assert.equal(row.stack, name, 'journal row stack');
      assert.equal(row.action, 'stop', 'journal row action');
      assert.equal(row.state, managedStopLoss ? 'pending' : 'succeeded', 'journal row state');
      if (!managedStopLoss) assert.equal(digest(), saved.journalDigest, 'committed journal changed across restart');
      stopStep('explicit fence');
      const fence = page.locator('form[action="/remote/deployment/recover"]');
      const recoveryCSRF = await fence.locator('input[name=_csrf]').inputValue();
      await fence.getByRole('checkbox').check();
      await fence.getByRole('button', { name: 'Check and fence request', exact: true }).click();
      if (managedStopLoss) {
        await page.getByText(/Outcome remains unresolved/).waitFor();
        stopStep('forged replay confirmation denied');
        const forged = await page.request.post(`${base}/remote/deployment/create`, { form: { _csrf: recoveryCSRF, id: saved.id, confirm: 'stop' } });
        assert.equal(forged.status(), 409, 'consumed confirmation was accepted after restart');
        stopStep('new preview denied while unresolved');
        await page.goto(deployURL);
        const preview = page.locator('form[action="/remote/deployment/stop-preview"]');
        await preview.getByRole('textbox').fill(name);
        const denied = page.waitForResponse(r => new URL(r.url()).pathname === '/remote/deployment/stop-preview');
        await preview.getByRole('button', { name: 'Preview Stop', exact: true }).click();
        assert.equal((await denied).status(), 409, 'new Stop preview was not fenced');
      } else await page.getByText(/State succeeded \u00b7 Effects complete/).waitFor();
      stopStep('independent Docker identities');
      const container = inspect(saved.container);
      assert.equal(container.Id, saved.container, 'container identity');
      assert.equal(container.State.Running, false, 'container running state');
      assert.equal(container.State.StartedAt, saved.started, 'container start identity');
      assert.equal(docker('network', 'inspect', '--format', '{{.Id}}', name), saved.bridge, 'bridge identity');
      assert.equal(sentinel(), saved.sentinel, 'unrelated running sentinel changed');
      assert.equal(count(saved.container), 1, 'recovery or denial replayed native Stop');
      console.log(`Managed Stop after actual Brine/agent restart: original ${managedStopLoss ? 'unknown request remains fenced' : 'committed request recovered'}; exact IDs and sentinel retained, no replay.`);
      return;
    }

    if (preparedPhase) {
      const container = () => docker('container', 'inspect', '--format', '{{.Id}} {{.Image}}', `${name}_web`).split(' ');
      const network = () => docker('network', 'inspect', '--format', '{{.Id}}', name);
      const journalDigest = () => createHash('sha256').update(fs.readFileSync(process.env.PILOT_JOURNAL)).digest('hex');
      if (preparedPhase === '--prepared-seed') {
        await review('Create stack');
        const old = container();
        assert.equal(old[1], docker('image', 'inspect', '--format', '{{.Id}}', process.env.PILOT_OLD_IMAGE));
        const updated = await fetch(`${base}/api/stacks/${name}/`, {
          method: 'PUT', headers: { ...api, 'Content-Type': 'application/json' },
          body: JSON.stringify({ pkl_content: preparedProject(process.env.PILOT_NEW_IMAGE) }),
        });
        assert.ok(updated.ok, `change pinned fixture image: HTTP ${updated.status}`);
        await stagePreview();
        await clickPilotStep(page.getByRole('button', {name: 'Prepare exact update'}), 'prepare exact update with grants disabled');
        await page.getByText(/does not support prepared updates with original-request recovery/).waitFor();
        assert.deepEqual(container(), old);
        fs.writeFileSync(checkpoint, JSON.stringify({ old, bridge: network() }), { mode: 0o600 });
        console.log('Prepared support disabled: browser refused preparation and original container is unchanged.');
        return;
      }
      const saved = JSON.parse(fs.readFileSync(checkpoint, 'utf8'));
      assert.equal(network(), saved.bridge);
      if (preparedPhase === '--prepared-apply') {
        assert.deepEqual(container(), saved.old);
        await stagePreview();
        await clickPilotStep(page.getByRole('button', {name: 'Prepare exact update'}), 'prepare exact update');
        try {
          await page.getByRole('heading', {name: `Prepared update for ${name}`}).waitFor();
        } catch (error) {
          console.log('TEMP page text:', (await page.locator('body').innerText()).replace(/\n+/g, ' | ').slice(0, 3000));
          console.log('TEMP containers:', docker('ps', '-a', '--filter', `label=dill.stack=${name}`, '--format', '{{.Names}} {{.Status}}'));
          throw error;
        }
        await page.getByText(process.env.PILOT_NEW_IMAGE, {exact:true}).waitFor();
        assert.deepEqual(container(), saved.old, 'preparation changed the container');
        assert.equal(await page.locator('form[action="/remote/deployment/create"]').count(), 0);
        const form = page.locator('form[action="/remote/deployment/apply-prepared"]');
        const statusURL = new URL(await page.getByRole('link', {name:'Open status link'}).getAttribute('href'), base);
        const id = statusURL.searchParams.get('id');
        assert.match(id, /^[a-f0-9]{32}$/);
        assert.equal(await form.locator('input[name=id]').inputValue(), id);
        const routePath = '**/remote/deployment/apply-prepared';
        let submissions = 0;
        await page.route(routePath, async route => {
          submissions++;
          try {
            await route.fetch({ maxRetries: 0, timeout: 365_000 });
          } finally {
            await route.abort('connectionclosed');
          }
        });
        await form.getByRole('checkbox').check();
        await Promise.all([
          page.waitForEvent('requestfailed', { predicate: r => r.method() === 'POST' && r.url().endsWith('/remote/deployment/apply-prepared'), timeout: 370_000 }),
          clickPilotStep(form.getByRole('button', {name: 'Apply prepared update'}), 'apply prepared update', { noWaitAfter: true }),
        ]);
        assert.equal(submissions, 1);
        const replacement = container();
        assert.notEqual(replacement[0], saved.old[0]);
        assert.equal(replacement[1], docker('image', 'inspect', '--format', '{{.Id}}', process.env.PILOT_NEW_IMAGE));
        assert.equal(network(), saved.bridge);
        fs.writeFileSync(checkpoint, JSON.stringify({ ...saved, replacement, id, statusURL: statusURL.href, journalDigest: journalDigest() }), { mode: 0o600 });
        console.log('Prepared confirmation replaced only the reviewed image; Chromium did not receive the submit response.');
        return;
      }
      assert.ok(['--prepared-offline', '--prepared-restart'].includes(preparedPhase));
      assert.match(saved.id, /^[a-f0-9]{32}$/);
      let posts = 0;
      page.on('request', r => { if (r.method() === 'POST' && new URL(r.url()).pathname.startsWith('/remote/deployment')) posts++; });
      const url = new URL(saved.statusURL);
      const expected = new URL(deployURL);
      expected.searchParams.set('id', saved.id);
      assert.equal(url.href, expected.href);
      const lookup = await page.goto(url.href);
      assert.equal(lookup.request().method(), 'GET');
      if (preparedPhase === '--prepared-offline') {
        await page.getByText(/Status unavailable.*does not mean the deployment had no effect/).waitFor();
        assert.equal(await page.getByText(/State succeeded|State failed/).count(), 0);
      } else {
        await page.getByText(/State succeeded · Effects complete/).waitFor();
      }
      assert.equal(await page.getByRole('textbox', {name:'Request ID'}).inputValue(), saved.id);
      assert.equal(posts, 0);
      assert.deepEqual(container(), saved.replacement);
      assert.equal(network(), saved.bridge);
      assert.equal(journalDigest(), saved.journalDigest, 'status lookup or restart modified deployment journal');
      console.log(`Prepared exact request ${preparedPhase === '--prepared-offline' ? 'unavailable during outage' : 'verified after original-agent restart'}; no replay and unchanged Docker identities.`);
      return;
    }

    if (!afterRestart) {
      await review('Create stack');
      const first = docker('inspect', '--format', '{{.Id}}', `${name}_web`);
      const network = docker('network', 'inspect', '--format', '{{.Id}}', name);
      const updated = await fetch(`${base}/api/stacks/${name}/`, {
        method: 'PUT', headers: { ...api, 'Content-Type': 'application/json' },
        body: JSON.stringify({ pkl_content: project('pilot-v2') }),
      });
      assert.ok(updated.ok, `update fixture workspace: HTTP ${updated.status}`);
      const outcome = await review('Update stack', true, process.env.PILOT_CANDIDATE === 'true');
      const container = docker('inspect', '--format', '{{.Id}}', `${name}_web`);
      assert.notEqual(container, first);
      assert.equal(docker('network', 'inspect', '--format', '{{.Id}}', name), network);
      assert.match(docker('logs', `${name}_web`), /pilot-v2/);
      if (process.env.PILOT_CANDIDATE === 'true') {
        const query = new URLSearchParams({host:'released-pilot',container});
        await page.goto(`${base}/remote/inspect?${query}`);
        const response = page.waitForResponse(r => new URL(r.url()).pathname === '/remote/container-memory' && r.request().method() === 'GET');
        await page.getByRole('button', {name:'Refresh memory', exact:true}).click();
        const snapshot = await response;
        if (process.env.PILOT_LEGACY_AGENT !== 'true') {
          assert.equal(snapshot.status(), 200, 'released v0.23.0 monitor did not produce memory evidence');
          const m = await snapshot.json();
          assert.ok(Number.isSafeInteger(m.memoryUsageBytes) && m.memoryUsageBytes > 0, 'real Docker did not produce positive raw bytes');
          assert.ok(Number.isFinite(Date.parse(m.observedAt)), 'missing or invalid Docker observation timestamp');
          await page.locator('#memory-sample').waitFor({state:'visible'});
          assert.equal(await page.locator('#memory-value').textContent(), m.memoryUsageBytes + ' bytes');
          assert.equal(await page.locator('#memory-observed').getAttribute('datetime'), m.observedAt);
          console.log('Packaged Brine and the enrolled native Dill monitor: exact running Docker container reported raw memory bytes and observation time in Chromium.');
        } else {
          assert.equal(snapshot.status(), 501, 'released v0.13.1 must not be advertised as supporting memory snapshots');
          await page.getByText('This target does not support container memory snapshots.').waitFor();
          assert.equal(await page.locator('#memory-sample').isVisible(), false);
          console.log('Released Dill v0.13.1 reports remote container memory as unsupported, not zero.');
        }
        assert.equal(docker('inspect', '--format', '{{.Id}} {{.State.Running}}', container), container + ' true');
        assert.equal(docker('network', 'inspect', '--format', '{{.Id}}', name), network);
        if (metricsPilot) await verifyMetrics(page, container, network, 'sample');
        else if (process.env.PILOT_LEGACY_AGENT === 'true') await verifyMetrics(page, container, network, 'unsupported');
      }
      fs.writeFileSync(checkpoint, JSON.stringify({ ...outcome, container, network }), { mode: 0o600 });
      return;
    }

    if (afterRemoval) {
      const saved = JSON.parse(fs.readFileSync(checkpoint, 'utf8'));
      assert.equal(await status(saved.statusURL), saved.receipt);
      await recoverManual();
      assert.equal(docker('ps', '-aq', '--filter', `label=dill.stack=${name}`), '');
      assert.equal(docker('network', 'inspect', '--format', '{{.Id}}', name), saved.network);
      await verifyGitPause(page, deployURL);
      return;
    }
    const { statusURL, receipt, container, network } = JSON.parse(fs.readFileSync(checkpoint, 'utf8'));
    const verified = await status(statusURL);
    if (receipt === null) {
      assert.match(verified, /State succeeded · Effects complete/);
      console.log('Original managed request first verified by GET after the agent outage and restart.');
    } else assert.equal(verified, receipt);
    await recoverManual();
    assert.equal(docker('inspect', '--format', '{{.Id}}', `${name}_web`), container);
    assert.equal(docker('network', 'inspect', '--format', '{{.Id}}', name), network);
    console.log('Same durable outcome and Docker identities after native Dill restart; status lookup used GET');
    await page.goto(deployURL);
    await page.getByLabel('Managed stack name').fill(name);
    await page.getByRole('button', { name: 'Preview removal' }).click();
    const removed = await confirm('Remove containers; keep data', process.env.PILOT_CANDIDATE === 'true');
    if (process.env.PILOT_CANDIDATE === 'true') {
      fs.writeFileSync(checkpoint, JSON.stringify({...removed, network}), {mode:0o600});
      return; // shell restarts both processes before explicit removal recovery
    }
    assert.equal(docker('ps', '-aq', '--filter', `label=dill.stack=${name}`), '');
    assert.equal(docker('network', 'inspect', '--format', '{{.Id}}', name), network);
    console.log('Manual lifecycle passed: update replaced the container; removal retained network identity');
    await verifyGitPause(page, deployURL);
  }
}

async function verifyMetrics(page, container, network, mode) {
  assert.match(container, /^[a-f0-9]{64}$/);
  assert.match(network, /^[a-f0-9]{64}$/);
  const state = () => docker('inspect', '--format', '{{.Id}} {{.State.Running}} {{.State.StartedAt}}', container);
  const before = state();
  assert.ok(before.startsWith(container + ' true '));
  const query = new URLSearchParams({host:'released-pilot',container});
  if (mode !== 'outage') {
    await page.goto(`${base}/remote/inspect?${query}`);
  }
  if (mode === 'sample') {
    assert.equal(docker('inspect', '--format', '{{index .Config.Labels "dill.stack"}}', container), name);
    assert.equal(docker('network', 'inspect', '--format', '{{.Id}}', name), network);
    const attached = id => JSON.parse(docker('inspect', '--format', '{{json .NetworkSettings.Networks}}', id))?.[name];
    assert.equal(attached(container)?.NetworkID, network, 'fixture container is not on its original network');
    const witness = `${process.env.PILOT_RESOURCE_PREFIX}-witness`;
    const peer = docker('run', '-d', '--pull', 'never', '--network', name, '--label', `dill.stack=${witness}`, 'docker.io/library/alpine:3.22', '/bin/sleep', '45');
    assert.match(peer, /^[a-f0-9]{64}$/);
    try {
      assert.equal(docker('inspect', '--format', '{{.State.Running}}', peer), 'true', 'fixture peer exited before the traffic check');
      const endpoint = attached(peer);
      assert.equal(endpoint?.NetworkID, network, 'fixture peer is not on the exact Docker network');
      assert.ok(isIPv4(endpoint.IPAddress), 'running fixture peer lacks a usable IPv4 address');
      // A TCP refusal from the sleeping peer proves both SYN and RST crossed
      // the bridge, without relying on a separate HTTP server or outside peer.
      const probe = spawnSync('docker', ['--context', 'default', 'exec', container, 'wget', '-Y', 'off', '-T', '2', '-O', '/dev/null', `http://${endpoint.IPAddress}:8080/`], {encoding:'utf8', timeout:5000});
      assert.ok(!probe.error && probe.status === 1 && /Connection refused/.test(probe.stderr), 'fixture peer did not refuse TCP on its own Docker network');
      assert.equal(docker('inspect', '--format', '{{.State.Running}}', peer), 'true', 'fixture peer exited during the traffic check');
    } finally {
      docker('rm', '-f', peer);
    }
    docker('exec', '-d', container, 'timeout', '-s', 'KILL', '15', 'sh', '-c', 'while :; do :; done');
  }
  if (mode === 'outage') {
    // An offline agent cannot render a fresh inspection; use the authenticated
    // same-origin endpoint for the already-verified exact target and container.
    const result = await page.request.get(`${base}/remote/container-metrics?${query}`);
    assert.equal(result.status(), 503);
    assert.match(await result.text(), /Target unavailable|Container metrics unavailable/);
  } else {
    const result = page.waitForResponse(r => new URL(r.url()).pathname === '/remote/container-metrics' && r.request().method() === 'GET');
    await page.getByRole('button', {name:'Refresh metrics', exact:true}).click();
    const response = await result;
    if (mode === 'unsupported') {
      assert.equal(response.status(), 501);
      await page.getByText('This target does not support container metrics snapshots.').waitFor();
      assert.equal(await page.locator('#metrics-sample').isVisible(), false);
    } else {
      assert.equal(response.status(), 200);
      const reading = await response.json();
      assert.ok(Number.isSafeInteger(reading.cpuBasisPoints) && reading.cpuBasisPoints > 0);
      assert.ok(Number.isFinite(Date.parse(reading.observedAt)));
      await page.locator('#metrics-sample').waitFor({state:'visible'});
      const cpu = BigInt(reading.cpuBasisPoints);
      assert.equal(await page.locator('#metrics-cpu').textContent(), (cpu/100n)+'.'+String(cpu%100n).padStart(2,'0')+'%');
      for (const [key, id] of [['memoryUsageBytes','memory'], ['networkRxBytes','rx'], ['networkTxBytes','tx']]) {
        assert.match(reading[key], /^[1-9][0-9]{0,19}$/);
        assert.equal(await page.locator(`#metrics-${id}`).textContent(), reading[key]+' bytes');
      }
      assert.equal(await page.locator('#metrics-observed').getAttribute('datetime'), reading.observedAt);
    }
  }
  assert.equal(state(), before, 'sampling changed the selected running container');
  assert.equal(docker('network', 'inspect', '--format', '{{.Id}}', name), network);
  console.log(`Remote metrics ${mode}: authenticated Chromium, exact original container and network retained.`);
}

async function verifyGitPause(page, deployURL) {
  const stack = `${process.env.PILOT_RESOURCE_PREFIX}-pause`;
  const source = process.env.PILOT_GIT_SOURCE;
  const git = (...args) => execFileSync('git', ['-C', source, ...args], { encoding: 'utf8' }).trim();
  const invalidCommit = git('rev-parse', 'HEAD');
  async function createGitWorkspace(name, branch) {
    const response = await fetch(`${base}/api/stacks/git`, {
      method: 'POST', headers: { ...api, 'Content-Type': 'application/json' },
      body: JSON.stringify({ name, git: { url: process.env.PILOT_GIT_URL, branch } }),
    });
    assert.ok(response.ok, `create synthetic Git workspace (${branch}): HTTP ${response.status}`);
  }

  async function settings(name = stack) {
    await page.goto(deployURL);
    await page.getByLabel('Git-backed Brine project').fill(name);
    const result = page.waitForResponse(r => r.request().method() === 'POST' && r.url().endsWith('/remote/deployment/git'));
    await page.getByRole('button', { name: 'Remote auto-deploy settings' }).click();
    return (await result).status();
  }

  async function enable(name) {
    assert.equal(await settings(name), 200);
    await page.locator('input[type=checkbox][value=trusted]').check();
    await page.getByRole('button', { name: 'Enable remote auto-deploy' }).click();
    await page.getByText(/State: ready/).waitFor();
  }

  await createGitWorkspace(stack, 'main');
  await enable(stack);
  const deadline = Date.now() + 90_000;
  let blocked = false;
  while (Date.now() < deadline) {
    await delay(3000);
    if (await settings() === 200 && await page.getByText(/State: blocked/).isVisible()) {
      blocked = true;
      break;
    }
  }
  assert.ok(blocked, 'remote Git policy did not enter blocked state during staging or preview');
  await page.getByRole('button', { name: 'Disable remote auto-deploy' }).waitFor();
  await page.getByText('Staging or preview did not complete. Inspect the receiver before taking further action.').waitFor();
  assert.match(await page.getByText(/State: blocked/).textContent(), new RegExp(invalidCommit));

  // A fresh valid commit must not implicitly clear the existing pause.
  fs.writeFileSync(`${source}/compose.pkl`, project('git-next').replace(name, stack));
  fs.writeFileSync(`${source}/dill.pkl`, schema);
  git('add', 'compose.pkl', 'dill.pkl');
  git('-c', 'user.name=Pilot', '-c', 'user.email=pilot@example.invalid', 'commit', '-qm', 'Synthetic valid successor');
  const successor = git('rev-parse', 'HEAD');
  const advertised = git('ls-remote', '--exit-code', process.env.PILOT_GIT_URL, 'refs/heads/main');
  assert.equal(advertised.split(/\s+/)[0], successor);

  // Enable a separate valid stack only after advertising the successor. Its
  // durable receipt proves the serial Git worker completed subsequent work.
  const witness = `${process.env.PILOT_RESOURCE_PREFIX}-witness`;
  git('switch', '-qc', 'witness');
  fs.writeFileSync(`${source}/compose.pkl`, project('git-witness').replace(name, witness));
  git('add', 'compose.pkl');
  git('-c', 'user.name=Pilot', '-c', 'user.email=pilot@example.invalid', 'commit', '-qm', 'Synthetic poll witness');
  await createGitWorkspace(witness, 'witness');
  await enable(witness);
  const stop = Date.now() + 90_000;
  let witnessed = false;
  while (Date.now() < stop) {
    await delay(3000);
    if (await settings(witness) === 200 && await page.getByText(/State: succeeded/).isVisible()) {
      witnessed = true;
      break;
    }
  }
  assert.ok(witnessed, 'no successful Git poll witness after advertising the successor');
  console.log('Witness deployment succeeded; disabling its Git policy before manual removal');
  await page.getByRole('button', { name: 'Disable remote auto-deploy' }).click();
  await page.getByRole('button', { name: 'Enable remote auto-deploy' }).waitFor();
  await page.goto(deployURL);
  await page.getByLabel('Managed stack name').fill(witness);
  await page.getByRole('button', { name: 'Preview removal' }).click();
  await page.locator('form[action="/remote/deployment/create"] input[type=checkbox]').check();
  const removal = page.waitForResponse(r => r.request().method() === 'POST' && r.url().endsWith('/remote/deployment/create'));
  await page.getByRole('button', { name: 'Remove containers; keep data' }).click();
  const removalResponse = await removal;
  assert.ok(removalResponse.ok(), `witness removal: HTTP ${removalResponse.status()}`);
  await page.getByText(/State succeeded · Effects complete/).waitFor();
  assert.equal(await settings(), 200);
  await page.getByText('Staging or preview did not complete. Inspect the receiver before taking further action.').waitFor();
  assert.match(await page.getByText(/State: blocked/).textContent(), new RegExp(invalidCommit));
  assert.equal(await page.getByRole('link', { name: /Look up pending request/ }).count(), 0);
  assert.equal(docker('ps', '-aq', '--filter', `label=dill.stack=${stack}`), '');
  assert.equal(docker('network', 'ls', '--filter', `name=^${stack}$`, '-q'), '');
  await page.getByRole('button', { name: 'Disable remote auto-deploy' }).waitFor();
  const journal = JSON.parse(fs.readFileSync(process.env.PILOT_JOURNAL, 'utf8'));
  assert.ok(journal.operations.some(row => row.stack === witness && row.state === 'succeeded'));
  assert.ok(!journal.operations.some(row => row.stack === stack), 'blocked Git project has an admitted operation');
  console.log('Enabled Git policy remained blocked while a separate Git stack deployed; final journal and Docker checks found no admission or matching resources for the blocked stack');
}

// Avoid Playwright call logs that could contain pairing or login values.
run().catch(error => {
  if (managedStopPhase) console.error(`Managed Stop ${managedStopPhase}: failed at step '${managedStopStep}'`);
  console.error(String(error.message).split('\n')[0]);
  process.exitCode = 1;
});
