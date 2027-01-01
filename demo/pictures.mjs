// What each picture of shots.json opens and keeps. A picture gets a signed-in page
// and answers what to keep: `parts` (selectors or locators, their box with even
// space around it) or the `window`. Without either, what `main` holds.

import { execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

/** The top bar and everything under it, down to the end of the content. */
const WITH_BAR = ['header', 'main > *'];

/** The session of sam, who has Propose on photos, as demo/seed.py leaves it. */
const SAM = fileURLToPath(new URL('./state/sam.json', import.meta.url));

const button = (page, name) => page.locator('main').getByRole('button', { name }).first();

/** On a page of sam: proposes a memory limit for photos. Answers what takes it back. */
async function propose(page) {
  const address = '/stacks/nas/photos?tab=compose';
  await page.go(address);
  await page.locator('[data-propose-file]:visible .cm-line', { hasText: 'image =' }).click();
  await page.keyboard.press('End');
  await page.keyboard.press('Enter');
  await page.keyboard.type('memLimit = 512.mib', { delay: 30 });
  await page.getByLabel('Note').fill('Keep the gallery from taking all the memory');
  await button(page, 'Propose').click();
  await page.locator('[data-propose-word]').waitFor();
  return async () => {
    await page.go(address);
    await button(page, 'Take back').click();
    await page.locator('dialog[open]').getByRole('button', { name: 'Take back' }).click();
    await page.locator('[data-propose-word]').waitFor({ state: 'detached' });
  };
}

/** Somebody watches a film on media, or no longer does: its recipe's check looks for this file. */
const watching = (yes) => execFileSync('docker', ['exec', 'media_jellyfin', ...(yes ? ['touch'] : ['rm', '-f']), '/cache/playing']);

/** The page of nas, this machine. */
async function ownHost(page) {
  await page.go('/hosts');
  await page.locator('[data-row][data-name="nas"] a[href^="/hosts/"]').last().click();
  await page.locator('#host-stop-all').waitFor();
  await page.settle();
}

/** A record of a stack's History tab. */
const record = (page, words) => page.locator('#panel-History section.stack-record', { hasText: words });

/** Hides the others around `one`, such as the other records of a History tab. */
async function alone(one) {
  await one.evaluate((kept) => { for (const other of kept.parentElement.children) if (other !== kept) other.style.display = 'none'; });
}

/** A record on its own with everything it holds. */
async function opened(page, address, words, until) {
  await page.go(address);
  const one = record(page, words);
  const found = await one.count();
  const it = one.nth(found - 1);
  await it.locator('button.ui-opens').first().click();
  await it.getByText(until).first().waitFor();
  await alone(it);
  await page.locator('#stack-snapshots').evaluate((e) => { e.style.display = 'none'; }).catch(() => {});
  return it;
}

/** A new, empty line in the recipe of media, under its memory limit. */
async function newLine(page) {
  await page.go('/stacks/nas/media/edit');
  await page.locator('.cm-content').click();
  await page.keyboard.press('Control+Home');
  for (let i = 0; i < 40; i++) await page.keyboard.press('ArrowDown');
  await page.locator('.cm-line', { hasText: 'memLimit = 384.mib' }).click();
  await page.keyboard.press('End');
  await page.keyboard.press('Enter');
  // Not half a line at the top edge of the editor.
  await page.locator('.cm-scroller').evaluate((scroller) => {
    const top = scroller.getBoundingClientRect().top;
    const first = [...scroller.querySelectorAll('.cm-line')].find((line) => line.getBoundingClientRect().top >= top);
    if (first) scroller.scrollTop += first.getBoundingClientRect().top - top;
  });
}

/** The height of a picture that starts at the top of `main` and ends under `last`. */
async function downTo(page, last, margin = 24) {
  const top = (await page.locator('main > *').first().boundingBox()).y;
  const box = await last.boundingBox();
  return box.y + box.height - top + 2 * margin;
}

/** The dashboard with a number for every host: the newest sample is a dash for a moment now and then. */
async function loaded(page) {
  for (let tries = 0; tries < 6; tries++) {
    await page.go('/');
    await page.waitForTimeout(1500);
    if (!(await page.locator('main').innerText()).includes('\u2014')) return;
    await page.waitForTimeout(4000);
  }
}

/** The card of the pages before signing in, with the same space around it. */
async function card(page) {
  await page.evaluate(() => {
    const boxed = [...document.querySelectorAll('body *')].find((e) => {
      const width = e.getBoundingClientRect().width;
      return width > 300 && width < 600 && parseFloat(getComputedStyle(e).borderTopWidth) > 0;
    });
    boxed.dataset.card = '';
  });
  return { parts: '[data-card]', margin: 48, height: 1000 };
}

/** A page of the settings, to the end of the Stacks part of their menu, or to `last` if that is lower. */
async function setting(page, address, last, { loaded = false } = {}) {
  if (!loaded) await page.go(address);
  const menu = page.locator('main').getByRole('link', { name: 'Files', exact: true });
  const heights = [await downTo(page, menu)];
  if (last) heights.push(await downTo(page, last));
  return { height: Math.max(...heights) };
}

/** Saves a changed recipe for a picture and gives back what puts the old one back. */
async function edited(page, lab, stack, from, to, file = 'compose.pkl') {
  const url = `/api/stacks/${stack}/files/${file}`;
  const headers = { Authorization: `Bearer ${lab.token}` };
  const answer = await page.request.get(url, { headers });
  const text = await answer.text();
  const content = text.startsWith('{') ? JSON.parse(text).content : text;
  if (!content.includes(from)) throw new Error(`${from} is not in ${stack}`);
  const put = async (value) => {
    const saved = await page.request.put(url, { headers, data: { content: value } });
    if (!saved.ok()) throw new Error(`saving ${stack}: ${saved.status()}`);
  };
  await put(content.replace(from, to));
  return () => put(content);
}

export const pictures = {
  dashboard: async ({ page }) => {
    await loaded(page);
    return { parts: WITH_BAR };
  },

  'dashboard-phone': Object.assign(async ({ page }) => {
    await loaded(page);
    return { window: {} };
  }, { context: { viewport: { width: 390, height: 844 } } }),

  'stack-overview': async ({ page }) => {
    await page.go('/stacks/nas/monitoring');
    // The usage columns fill after the page.
    await page.getByText('MiB').first().waitFor();
    return {};
  },

  // Before plan, whose edits would show here as more versions.
  history: async ({ page }) => {
    await page.go('/stacks/nas/monitoring?tab=history');
    await record(page, 'Deploy failed').waitFor();
    return {};
  },

  plan: async ({ page, lab }) => {
    // Prometheus reads itself more often: its file and nothing else.
    const restore = await edited(page, lab, 'local/monitoring', 'scrape_interval: 30s', 'scrape_interval: 15s\n  evaluation_interval: 15s', 'prometheus.yml');
    try {
      await page.go('/stacks/nas/monitoring');
      await button(page, /^Plan/).click();
      await button(page, /^Apply to/).waitFor();
      await page.settle();
    } catch (error) {
      await restore();
      throw error;
    }
    return { after: restore };
  },

  editor: async ({ page }) => {
    await newLine(page);
    // Half a word is a mistake until it is typed out: that is not the subject here.
    await page.addStyleTag({ content: '.ed-problems { visibility: hidden; }' });
    await page.keyboard.type('re', { delay: 80 });
    await page.locator('.cm-tooltip-autocomplete').waitFor();
    await page.waitForTimeout(600);
    return { parts: ['main > *', '.cm-tooltip'], keepFocus: true };
  },

  hosts: async ({ page }) => {
    await page.go('/hosts');
    for (const name of ['nas', 'pi']) await page.locator('main').getByRole('button', { name: new RegExp(`^${name}`) }).first().click();
    await page.settle();
    await page.waitForTimeout(1500);
    return {};
  },

  logs: async ({ page }) => {
    await page.go('/stacks/nas/rss?tab=logs');
    await page.getByText('Starting HTTP server').waitFor();
    return {};
  },

  'stacks-table': async ({ page }) => {
    await page.go('/stacks');
    await page.getByText('photos.example.com').waitFor();
    return {};
  },

  'new-stack': async ({ page }) => {
    await page.go('/stacks/new');
    return {};
  },

  // The same page without the other ways to start: the apps and their search.
  catalog: async ({ page }) => {
    await page.go('/stacks/new');
    return { parts: ['label.new-search', '#new-apps'] };
  },

  'catalog-app': async ({ page }) => {
    await page.go('/stacks/new');
    const app = button(page, /^Miniflux/);
    await app.click();
    await page.getByText(/^Name, port/).click();
    // The other apps go; this one's questions stay under it.
    await app.evaluate((kept) => { for (const other of kept.parentElement.querySelectorAll(':scope > button')) if (other !== kept) other.style.display = 'none'; });
    await page.settle();
    return { parts: ['#new-apps'], margin: 14 };
  },

  'editor-error': async ({ page }) => {
    await newLine(page);
    await page.keyboard.type('restart = "allways"', { delay: 30 });
    await page.keyboard.press('Escape');
    await button(page, 'Validate').click();
    await page.getByText('Expected value of type').first().waitFor();
    await page.waitForTimeout(800);
    return {};
  },

  'plan-problem': async ({ page, lab }) => {
    // photos asks for the port that passwords has.
    const restore = await edited(page, lab, 'local/photos', 'published = 8085', 'published = 8087');
    try {
      await page.go('/stacks/nas/photos');
      await button(page, /^Plan/).click();
      await page.getByText('passwords_vaultwarden publishes it').first().waitFor();
      await page.settle();
    } catch (error) {
      await restore();
      throw error;
    }
    return { after: restore };
  },

  'deploy-done': async ({ page }) => {
    const it = await opened(page, '/stacks/nas/rss?tab=history', 'Deployed', 'Miniflux healthy');
    return { parts: [it], margin: 16 };
  },

  'deploy-rolled-back': async ({ page }) => {
    await opened(page, '/stacks/nas/monitoring?tab=history', 'Deploy failed, rolled back', 'Put grafana back');
    return {};
  },

  'going-back': async ({ page }) => {
    await page.go('/stacks/nas/rss?tab=history');
    await button(page, /postgres:17\.11/).click();
    await button(page, /^Go back on/).waitFor();
    await page.settle();
    return {};
  },

  'files-restore': async ({ page }) => {
    const it = await opened(page, '/stacks/nas/git?tab=history', 'Version 2', 'compose.pkl');
    await page.settle();
    return { parts: [it], margin: 16 };
  },

  variables: async ({ page }) => {
    await page.go('/stacks/nas/rss?tab=variables');
    await page.locator('input[value="maya"]').waitFor();
    await page.locator('#panel-Variables section.stack-part:not(#variables)').evaluate((e) => { e.style.display = 'none'; });
    return {};
  },

  secrets: async ({ page }) => {
    await page.go('/stacks/nas/git?tab=variables');
    const panel = page.locator('section.stack-part', { has: page.locator('#stack-secrets-title') });
    await panel.getByText('Not set').waitFor();
    return { parts: [panel] };
  },

  provider: async ({ page }) => {
    await page.go('/settings/secrets');
    await button(page, 'Add provider').click();
    await page.getByLabel('Name', { exact: true }).fill('apps');
    await page.locator('#provider-vault-endpoint').fill('https://vault.example.com');
    await page.locator('#provider-vault-path').fill('brine');
    await page.settle();
    return { height: await downTo(page, page.locator('#add-provider button[type=submit]')) };
  },

  'secret-bind': async ({ page }) => {
    await page.go('/stacks/nas/git?tab=variables');
    const panel = page.locator('section.stack-part', { has: page.locator('#stack-secrets-title') });
    await panel.getByText('Bind', { exact: true }).first().click();
    await panel.getByLabel('Vault relative path').first().fill('apps/forgejo/mailer');
    await panel.getByLabel('Vault property').first().fill('password');
    return { parts: [panel] };
  },

  jobs: async ({ page }) => {
    await page.go('/stacks/nas/rss?tab=jobs');
    await page.locator('#job-backup-opens').click();
    await page.locator('#job-backup [data-job-run] button.ui-opens').first().click();
    await page.locator('#job-backup [data-job-run]').first().getByText('Saved ').waitFor();
    return {};
  },

  'image-update': async ({ page }) => {
    await page.go('/stacks/nas/rss');
    await page.locator('main button.ui-opens').first().click();
    await page.locator('[data-update-rule]').first().click();
    await page.getByText(/waits until/).waitFor();
    await page.getByText('MiB').first().waitFor();
    return {};
  },

  'updates-settings': async ({ page }) => {
    return setting(page, '/settings/updates');
  },

  'backups-tab': async ({ page }) => {
    await page.go('/stacks/nas/rss?tab=backups');
    await page.getByText(/^Saved/).filter({ visible: true }).first().waitFor();
    return { height: await downTo(page, page.locator('main').getByText('Add destination', { exact: true }).filter({ visible: true }).first(), 28) };
  },

  'restore-data': async ({ page }) => {
    await page.go('/stacks/nas/rss?tab=history');
    await button(page, 'Restore data').click();
    await button(page, /^Restore data on/).waitFor();
    await page.settle();
    return {};
  },

  'bring-in': async ({ page }) => {
    await page.go('/stacks/new?host=local&project=wiki');
    await page.locator('.cm-editor').getByText('nginx').waitFor();
    const crumbs = page.locator('main nav').first();
    return { parts: [crumbs, page.getByRole('heading', { name: /^Bring in/ }), '.cm-editor'], margin: 14 };
  },

  'take-over': async ({ page }) => {
    await page.go('/stacks/nas/linkding');
    await button(page, /^Plan/).click();
    const tick = page.getByRole('checkbox', { name: 'Take over' });
    await tick.waitFor();
    await page.settle();
    // Brine 0.46.1 does not send the tick on: the form that plans again has no
    // field for it. With the field, the review is Brine's own.
    await page.locator('#host-replan-form').evaluate((form) => {
      if (!form.elements.namedItem('replace')) form.append(Object.assign(document.createElement('input'), { type: 'hidden', name: 'replace' }));
    });
    await tick.click();
    await button(page, /^(Apply|Take over)/).waitFor();
    await page.settle();
    return {};
  },

  containers: async ({ page }) => {
    await page.go('/containers');
    await page.getByText('Other tools', { exact: true }).waitFor();
    // Down to the end of the first host: its stacks and what others run there.
    return { height: await downTo(page, page.getByRole('button', { name: /^brine/ })) };
  },

  resources: async ({ page }) => {
    await page.go('/resources');
    await page.getByRole('tab', { name: 'Volumes' }).or(page.getByRole('link', { name: 'Volumes' })).click();
    await page.settle();
    await page.getByText('rss_db').first().waitFor();
    // The list is long: end it after a row.
    return { height: await downTo(page, page.locator('main').getByText('photos_thumbnails', { exact: true }).first(), 18) };
  },

  images: async ({ page }) => {
    await page.go('/resources');
    await page.getByText('Disk usage').first().click();
    await page.settle();
    await page.waitForTimeout(3000);
    return {};
  },

  console: Object.assign(async ({ page, lab }) => {
    // Brine offers consoles over HTTPS or at a loopback address in numbers, which
    // the name localhost is not to it.
    const at = lab.url.replace('localhost', '127.0.0.1');
    await page.goto(`${at}/login`);
    await page.getByText('Use the owner password').click();
    await page.fill('input[name="user"]', lab.user);
    await page.fill('input[name="password"]', lab.password);
    await Promise.all([page.waitForURL((url) => !url.pathname.startsWith('/login')), page.click('button[type="submit"]')]);
    await page.go(`${at}/containers`);
    await button(page, /^status/).click();
    const link = page.locator('main a[href*="/hosts/"][href*="/containers/"]:not([href*="#"])').last();
    await page.go(`${at}${await link.getAttribute('href')}`);
    await button(page, 'Console').click();
    await page.getByRole('button', { name: 'Start console' }).click();
    await page.getByText('Console connected.').waitFor();
    // The prompt comes a moment later, and what is typed before it is lost.
    await page.waitForTimeout(1500);
    await page.locator('dialog[open] .xterm').click();
    for (const line of ['head -n 4 /etc/os-release', 'node --version', 'ls -lh data', 'df -h /app/data', 'du -sh data']) {
      await page.keyboard.type(line, { delay: 40 });
      await page.keyboard.press('Enter');
      await page.waitForTimeout(800);
    }
    return { parts: ['dialog[open] > *'], keepFocus: true };
  }, { signedOut: true }),

  'host-page': async ({ page }) => {
    await page.go('/hosts');
    await page.locator('main').getByRole('link', { name: 'Open' }).last().click();
    await page.getByText('Load per core').waitFor();
    await page.settle();
    await page.waitForTimeout(1500);
    return { height: await downTo(page, button(page, 'Change').last()) };
  },

  'add-host': async ({ page }) => {
    await page.go('/hosts');
    await button(page, 'Add host').click();
    const dialog = page.locator('dialog[open]');
    await dialog.getByLabel('Name', { exact: true }).fill('media-server');
    await dialog.getByRole('radio', { name: /Deploy/ }).check();
    const address = dialog.locator('#host-brine-url');
    if (!await address.isVisible()) await dialog.getByText("Brine's address").click();
    await address.fill('https://brine.example.com');
    await dialog.getByRole('button', { name: 'Create command' }).click();
    await dialog.getByText(/BRINE_JOIN=/).first().waitFor();
    // The join code is a secret, also one for a host that will never come.
    await dialog.evaluate((root) => {
      const walk = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      for (let node = walk.nextNode(); node; node = walk.nextNode()) {
        node.nodeValue = node.nodeValue.replace(/BRINE_JOIN=\S+/g, `BRINE_JOIN=${'\u2022'.repeat(32)}`);
      }
    });
    if (/brine1\./.test(await dialog.innerText())) throw new Error('the join code is still on the page');
    // The dialog's element is as large as the window: cut around what is in it.
    const words = [dialog.getByRole('heading').first(), dialog.getByText(/BRINE_JOIN=/).first(), dialog.getByRole('button', { name: 'Copy command' })];
    return { parts: words, margin: 52 };
  },

  'compose-convert': async ({ page }) => {
    await page.go('/stacks/new');
    await page.getByRole('tab', { name: 'Compose' }).click();
    await page.getByLabel('Compose file').fill(COMPOSE);
    await page.locator('#compose-stack-name').fill('paperless');
    await page.getByRole('radio', { name: 'No, it is new' }).check();
    await button(page, 'Convert').click();
    await page.getByText('Check before you create').waitFor();
    await page.settle();
    // What was pasted gives way to what it became.
    await page.locator('#compose-source').evaluate((e) => { e.style.display = 'none'; });
    return {};
  },

  'git-repository': async ({ page }) => {
    await page.go('/repositories/homelab');
    // Down to this page's own line in the list of Settings.
    return { height: await downTo(page, page.locator('.ui-settings-nav, nav').getByRole('link', { name: 'Catalogs' })) };
  },

  'git-access': async ({ page }) => {
    await page.go('/settings/git');
    // The forms for other hosts' keys go on for long, and are cut off here.
    await page.locator('section[aria-labelledby="git-ssh"]').evaluate((from) => {
      for (let each = from; each; each = each.nextElementSibling) each.style.visibility = 'hidden';
    });
    return setting(page, page.url(), page.locator('#git-clone-how'), { loaded: true });
  },

  'git-push': async ({ page }) => {
    await page.go('/stacks/nas/notes/change');
    if (await page.getByText('has no pending change').count()) {
      await page.go('/stacks/nas/notes/edit');
      await page.locator('.cm-line', { hasText: 'image =' }).first().click();
      await page.keyboard.press('End');
      await page.keyboard.press('Enter');
      await page.keyboard.type('memLimit = 256.mib', { delay: 30 });
      await page.keyboard.press('Escape');
      await button(page, 'Save').click();
      await page.waitForURL((url) => !url.pathname.endsWith('/edit'));
      await page.go('/stacks/nas/notes/change');
    }
    await page.locator('input[value="Update notes from Brine"]').or(page.getByLabel('Message')).first().waitFor();
    return {
      after: async () => {
        await button(page, 'Discard').click();
        const sure = page.locator('dialog[open]').getByRole('button', { name: /Discard/ });
        await sure.click({ timeout: 3000 }).catch(() => {});
        await page.waitForTimeout(1500);
      },
    };
  },

  groups: async ({ page }) => {
    await page.go('/settings/groups');
    return { height: await downTo(page, page.locator('main').getByText('Name and note').nth(1), 14) };
  },

  routines: async ({ page }) => {
    await page.go('/routines');
    await page.getByText('Restart the apps').first().click();
    await page.locator('[data-item]').first().waitFor();
    await page.settle();
    return {};
  },

  'routine-asks': async ({ page }) => {
    watching(true);
    await page.go('/routines');
    await page.getByText('Restart the media').first().click();
    await page.locator('#routine-plan').click();
    await page.locator('#routine-run').click({ timeout: 120_000 });
    await page.locator('#routine-again').waitFor({ timeout: 180_000 });
    await page.settle();
    return { after: async () => { await page.locator('#routine-end').click(); watching(false); } };
  },

  'not-now': async ({ page }) => {
    watching(true);
    await page.go('/stacks/nas/media');
    await button(page, 'Stop').click();
    const dialog = page.locator('dialog[open]');
    await dialog.getByRole('button', { name: 'Stop', exact: true }).click().catch(() => {});
    await page.getByText('Alex is watching a film').first().waitFor({ timeout: 60_000 });
    await page.settle();
    return { parts: ['dialog[open] > *'], keepFocus: true, after: async () => watching(false) };
  },

  'stop-all': async ({ page }) => {
    await ownHost(page);
    await page.locator('#host-stop-all').click();
    await page.locator('#host-stop-all-confirm').waitFor();
    await page.settle();
    return { parts: ['dialog[open] > *'], keepFocus: true };
  },

  'stopped-for-maintenance': async ({ page }) => {
    await ownHost(page);
    await page.locator('#host-stop-all').click();
    await page.locator('#host-stop-all-confirm').click();
    await page.locator('#host-bring-back').waitFor({ timeout: 600_000 });
    await page.settle();
    return { height: await downTo(page, page.locator('.hosts-summary')), after: async () => {
      await page.locator('#host-bring-back').click();
      await page.locator('#host-maintenance-stop').waitFor();
      await page.locator('#host-maintenance-stop').waitFor({ state: 'detached', timeout: 600_000 });
    } };
  },

  move: async ({ page }) => {
    await page.go('/stacks/nas/rss/move');
    await page.locator('main select').selectOption({ label: 'pi' });
    await button(page, 'Review').click();
    const confirm = page.getByText('Type rss to continue');
    await confirm.waitFor({ timeout: 120_000 });
    await page.settle();
    return { height: await downTo(page, button(page, 'Move'), 28) };
  },

  alerts: async ({ page }) => {
    await page.go('/settings/alerts');
    return { height: await downTo(page, page.getByPlaceholder('Optional').last(), 20) };
  },

  webhooks: async ({ page }) => {
    await page.go('/settings/webhooks#incoming');
    await page.getByText('Restart files every night').waitFor();
    // The requests are none yet: only the triggers and the schedules.
    await page.locator('.hooks-heading', { hasText: 'Requests' }).evaluate((from) => {
      for (let each = from; each; each = each.nextElementSibling) each.style.visibility = 'hidden';
    });
    return setting(page, page.url(), page.locator('main').getByText(/Daily 04:30/).first(), { loaded: true });
  },

  audit: async ({ page }) => {
    await page.go('/settings/audit');
    await page.locator('main input[type="search"], main input[placeholder="Filter log"]').first().fill('rss');
    await page.waitForTimeout(1000);
    await page.settle();
    // The looks at a move are what taking the pictures itself leaves behind.
    await page.locator('#audit-results li[data-row]', { hasText: 'Review move' })
      .evaluateAll((rows) => { for (const row of rows) row.style.display = 'none'; });
    await button(page, /Change update rule/).click();
    await page.waitForTimeout(1000);
    return setting(page, page.url(), undefined, { loaded: true });
  },

  activity: async ({ page }) => {
    await page.go('/activity');
    await page.getByText('Failed, restored').first().waitFor();
    return {};
  },

  'sign-in': Object.assign(async ({ page }) => {
    await page.go('/login');
    return card(page);
  }, { signedOut: true }),

  'second-factor': async ({ page, lab }) => {
    await page.go('/settings/second-factor');
    await page.getByLabel('Current password').fill(lab.password);
    await page.getByRole('button', { name: 'Continue' }).click();
    await page.getByText('Scan this with your app').waitFor();
    // Neither the QR code nor its key may be readable.
    const hidden = await page.evaluate(() => {
      let found = 0;
      for (const picture of document.querySelectorAll('img, svg, canvas')) {
        if (picture.getBoundingClientRect().width > 100) { picture.style.filter = 'blur(7px)'; found++; }
      }
      const walk = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
      for (let node = walk.nextNode(); node; node = walk.nextNode()) {
        if (/^\s*([A-Z2-7]{4} ){5,}[A-Z2-7]+\s*$/.test(node.nodeValue)) { node.nodeValue = node.nodeValue.replace(/[A-Z2-7]/g, '\u2022'); found++; }
      }
      return found;
    });
    if (hidden < 2) throw new Error('the QR code or its key was not found to hide');
    return card(page);
  },

  people: async ({ page }) => setting(page, '/settings/people'),

  person: async ({ page }) => setting(page, '/settings/people/access?handle=sso:sam'),

  proposal: Object.assign(async ({ page }) => {
    const takeBack = await propose(page);
    // The page as it is when sam comes back to it.
    await page.go('/stacks/nas/photos?tab=compose');
    await page.locator('[data-propose-file]:visible .cm-content').waitFor();
    return { after: takeBack };
  }, { context: { storageState: SAM } }),

  'proposal-review': async ({ page, browser, lab }) => {
    // sam proposes in a browser of their own, and the owner looks.
    const theirs = await browser.newContext({ baseURL: lab.url, storageState: SAM });
    const sam = await theirs.newPage();
    sam.go = (path) => sam.goto(path);
    const takeBack = await propose(sam);
    await page.go('/stacks/nas/photos');
    await page.go(await page.locator('main a[href^="/drafts/"]').first().getAttribute('href'));
    await page.getByText('The check found the stack file valid.').waitFor();
    await page.settle();
    return { after: async () => { await takeBack(); await theirs.close(); } };
  },

  approval: async ({ page }) => {
    await page.go('/stacks/nas/files');
    await page.locator('main').getByRole('button', { name: 'Review' }).or(page.locator('main').getByRole('link', { name: 'Review' })).first().click();
    await button(page, /^Approve/).waitFor();
    await page.settle();
    return {};
  },

  tokens: async ({ page }) => {
    await page.go('/settings/tokens');
    await page.getByLabel('Name', { exact: true }).fill('uptime-check');
    await page.getByLabel('Ends after').first().fill('30');
    return setting(page, page.url(), button(page, 'Save').last(), { loaded: true });
  },

  'agent-access': async ({ page }) => {
    await page.go('/settings/agents');
    return { height: await downTo(page, button(page, 'Copy').first(), 16) };
  },

  'backup-settings': async ({ page }) => {
    await page.go('/settings/backup');
    // Where the stacks' backups go is another matter, and is cut off here.
    await page.getByRole('heading', { name: 'Destinations for stacks' }).evaluate((from) => {
      for (let each = from; each; each = each.nextElementSibling) each.style.visibility = 'hidden';
    });
    return setting(page, page.url(), page.getByText(/^brine-\d{8}T/).first(), { loaded: true });
  },

  palette: async ({ page }) => {
    await loaded(page);
    await page.getByRole('button', { name: 'Search or run a command' }).click();
    await page.keyboard.type('media', { delay: 80 });
    await page.waitForTimeout(800);
    return { window: { height: 560 }, keepFocus: true };
  },
};

/** A made-up Compose file with a few things to say about it. */
const COMPOSE = `services:
  paperless:
    image: ghcr.io/paperless-ngx/paperless-ngx:2.17.1
    container_name: paperless
    restart: unless-stopped
    ports:
      - "8000:8000"
    environment:
      PAPERLESS_URL: https://paper.example.com
      PAPERLESS_DBPASS: change-me
    volumes:
      - data:/usr/src/paperless/data
      - ./consume:/usr/src/paperless/consume
    depends_on:
      - broker
  broker:
    image: redis:8.2-alpine
    restart: unless-stopped
volumes:
  data:
`;
