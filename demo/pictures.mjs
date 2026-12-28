// What each picture of shots.json opens and keeps. A picture gets a signed-in page
// and answers what to keep: `parts` (selectors or locators, their box with even
// space around it) or the `window`. Without either, what `main` holds.

/** The top bar and everything under it, down to the end of the content. */
const WITH_BAR = ['header', 'main > *'];

const button = (page, name) => page.locator('main').getByRole('button', { name }).first();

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

/** Saves a changed recipe for a picture and gives back what puts the old one back. */
async function edited(page, lab, stack, from, to) {
  const url = `/api/stacks/${stack}/files/compose.pkl`;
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
    await page.go('/');
    return { parts: WITH_BAR };
  },

  'stack-overview': async ({ page }) => {
    await page.go('/stacks/nas/monitoring');
    // The usage columns fill after the page.
    await page.getByText('MiB').first().waitFor();
    return {};
  },

  plan: async ({ page }) => {
    await page.go('/stacks/nas/media');
    await page.getByRole('button', { name: /^Plan/ }).first().click();
    await page.getByRole('button', { name: /^Apply to/ }).waitFor();
    await page.settle();
    return {};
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

  history: async ({ page }) => {
    await page.go('/stacks/nas/monitoring?tab=history');
    await record(page, 'Deploy failed').waitFor();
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

  'secret-bind': async ({ page }) => {
    await page.go('/stacks/nas/git?tab=variables');
    const panel = page.locator('section.stack-part', { has: page.locator('#stack-secrets-title') });
    await panel.getByText('Bind', { exact: true }).first().click();
    await panel.getByLabel('Vault relative path').first().fill('apps/forgejo/mailer');
    await panel.getByLabel('Vault property').first().fill('password');
    return { parts: [panel] };
  },

  jobs: async ({ page }) => {
    await opened(page, '/stacks/nas/rss?tab=history', 'Ran backup', 'job backup');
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
    await page.go('/settings/updates');
    // The settings' own menu goes on further than its Stacks part.
    return { height: await downTo(page, page.locator('main').getByRole('link', { name: 'Files', exact: true })) };
  },

  'backups-tab': async ({ page }) => {
    await page.go('/stacks/nas/rss?tab=backups');
    await page.getByText(/^Succeeded/).filter({ visible: true }).first().waitFor();
    return {};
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
    return {};
  },

  images: async ({ page }) => {
    await page.go('/resources');
    await page.getByText('Disk usage').first().click();
    await page.settle();
    await page.waitForTimeout(3000);
    return {};
  },
};
