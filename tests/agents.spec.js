const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');
const root = process.env.BRINE_AGENTS_BASE_URL;
const password = 'fixture-only-not-a-secret';

// The drafts are the fixture's own and are used up, so the tests keep their order.
test.describe.configure({ mode: 'serial' });

async function signIn(page, next) {
  await page.goto(`${root}/login?next=${encodeURIComponent(next)}`);
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill(password);
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL(`**${next}`);
}

async function fitsEverywhere(page, name) {
  for (const theme of ['light', 'dark']) {
    for (const width of [1440, 390]) {
      await page.setViewportSize({ width, height: 1000 });
      await page.evaluate(value => { localStorage.setItem('theme', value); document.documentElement.dataset.theme = value; }, theme);
      expect(await page.evaluate(() => document.documentElement.scrollWidth), `${name} ${theme} ${width}`).toBeLessThanOrEqual(width);
      await page.screenshot({ path: test.info().outputPath(`${name}-${theme}-${width}.png`), fullPage: true });
    }
  }
  await page.setViewportSize({ width: 1440, height: 1000 });
}

test('The MCP server and its tools are switched on with the password, by keyboard', async ({ page }) => {
  await signIn(page, '/settings/agents');
  await expect(page.getByRole('navigation', { name: 'Settings sections' }).getByRole('link', { name: 'Agents' })).toHaveAttribute('aria-current', 'page');
  const server = page.getByRole('checkbox', { name: 'MCP server' });
  await expect(server).not.toBeChecked();
  await expect(page.getByRole('checkbox', { name: 'Read logs' })).not.toBeChecked();
  await expect(page.getByText('claude mcp add')).toHaveCount(0);

  await server.focus();
  await page.keyboard.press('Space');
  await page.keyboard.press('Tab'); // the help of the next switch
  await page.keyboard.press('Tab');
  await expect(page.getByRole('checkbox').nth(1)).toBeFocused();
  await page.getByRole('button', { name: 'Save', exact: true }).click();
  await expect(page.getByRole('main').getByRole('status')).toContainText('Nothing was changed');
  await expect(server).not.toBeChecked();

  await server.check();
  await page.getByLabel(/password/i).fill(password);
  await page.keyboard.press('Enter');
  await expect(page.getByText('Saved.')).toBeVisible();
  await expect(server).toBeChecked();
  await expect(page.getByText('claude mcp add')).toContainText(`${root}/mcp`);
  await expect(page.getByText('claude mcp add')).toContainText('YOUR_TOKEN');
  await fitsEverywhere(page, 'settings');

  await server.uncheck();
  await page.getByRole('button', { name: 'Save', exact: true }).click();
  await expect(page.getByText('Saved.')).toBeVisible();
  await expect(server).not.toBeChecked();
});

test('A token for an agent is made for chosen stacks', async ({ page }) => {
  await signIn(page, '/settings/tokens');
  const stacks = page.getByRole('group', { name: 'Stacks' });
  await expect(stacks).toBeHidden();
  await page.getByLabel('Name', { exact: true }).fill('coding-agent');
  await page.getByLabel('Role').selectOption({ label: 'Agent' });
  await expect(stacks).toBeVisible();
  await stacks.getByLabel('homepage').check();
  await expect(page.getByRole('checkbox', { name: /logs/ })).not.toBeChecked();
  const values = page.getByRole('checkbox', { name: "Read the values of these stacks' variables" });
  await expect(values).not.toBeChecked();
  await expect(values).toHaveAccessibleDescription(/learn every value its stack files may read/);
  await fitsEverywhere(page, 'token');
  await page.getByLabel(/password/i).fill(password);
  await page.getByRole('button', { name: 'Create' }).click();
  await expect(page.getByRole('main').getByRole('status')).toContainText('coding-agent');
  await expect(page.getByRole('row', { name: /coding-agent/ })).toContainText('homepage');
});

test('A limited token is made for chosen stacks by keyboard, and its end has a default', async ({ page }) => {
  await signIn(page, '/settings/tokens');
  const stacks = page.getByRole('group', { name: 'Stacks' });
  const all = page.getByRole('checkbox', { name: 'All stacks, later ones too' });
  await expect(all).toBeHidden();
  const ends = page.getByLabel('Ends after');
  await expect(ends).toHaveValue('90');
  await page.getByLabel('New tokens end after').fill('45');
  await page.keyboard.press('Enter');
  await expect(page.getByText('Saved.')).toBeVisible();
  await expect(ends).toHaveValue('45');

  await page.getByLabel('Name', { exact: true }).fill('nightly');
  await page.keyboard.press('Tab');
  await page.getByLabel('Role').selectOption({ label: 'Limited' });
  await expect(page.getByText('from Git: reads only').first()).toBeHidden();
  await page.keyboard.press('Tab'); // from the help of the role to the role
  await page.keyboard.press('Tab');
  await expect(page.getByRole('radio', { name: /Read what is running/ })).toBeFocused();
  await page.keyboard.press('ArrowDown');
  await expect(page.getByRole('radio', { name: /Also plan/ })).toBeChecked();
  await page.keyboard.press('Tab');
  await expect(all).toBeFocused();
  await page.keyboard.press('Space');
  await expect(stacks.getByLabel('homepage')).toBeHidden();
  await page.keyboard.press('Space');
  await expect(stacks.getByLabel('homepage')).toBeVisible();
  await stacks.getByLabel('homepage').focus();
  await page.keyboard.press('Space');
  await fitsEverywhere(page, 'limited');
  // The filter keeps what is ticked in sight, and Enter in it sends nothing.
  const filter = stacks.getByRole('searchbox', { name: 'Filter stacks' });
  await filter.fill('ORCH');
  await expect(stacks.getByLabel('orchard')).toBeVisible();
  await expect(stacks.getByLabel('homepage')).toBeChecked();
  await expect(stacks.getByLabel('homepage')).toBeVisible();
  await expect(stacks.getByLabel('bakery')).toBeHidden();
  await fitsEverywhere(page, 'filtered');
  await filter.fill('nothing like it');
  await expect(stacks.getByText('No stack like this.')).toBeVisible();
  await page.getByLabel(/password/i).fill(password);
  await filter.press('Enter');
  await expect(page.getByRole('main').getByRole('code')).toHaveCount(0);
  await filter.fill('');
  await expect(stacks.getByLabel('bakery')).toBeVisible();
  await all.check();
  await expect(filter).toBeHidden();
  await all.uncheck();
  await page.getByLabel(/password/i).fill(password);
  await page.keyboard.press('Enter');
  const made = page.getByRole('main').getByRole('status');
  await expect(made).toContainText('nightly');
  const secret = await made.getByRole('code').textContent();
  const row = page.getByRole('row', { name: /nightly/ });
  await expect(row).toContainText('plan: homepage');
  await expect(row).toContainText('never');
  const pages = await page.request.get(`${root}/settings/tokens`, { headers: { Authorization: `Bearer ${secret}`, Accept: 'application/json' } });
  expect(pages.status()).toBe(403);
  await page.goto(`${root}/settings/tokens`);
  await expect(row).toContainText(':00 UTC');
  await expect(page.getByRole('main')).not.toContainText(secret);
  await fitsEverywhere(page, 'limited made');
});

test('The stack and Attention lead to a draft, which shows what it asks for and is accepted', async ({ page }) => {
  await signIn(page, '/attention');
  await expect(page.getByRole('main').getByText('Drafts to review').first()).toBeVisible();
  await page.goto(`${root}${stackPath('homepage')}`);
  const alert = page.locator('#stack-drafts');
  await expect(alert).toContainText('2 drafts to review');
  // The check is held back, to see the page before it answers.
  let check;
  const held = new Promise(resolve => { check = resolve; });
  await page.route('**/drafts/*/review', async route => { await held; await route.continue(); });
  await alert.getByRole('link', { name: /Review/ }).focus();
  await page.keyboard.press('Enter');
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Draft for homepage');
  const accept = page.getByRole('button', { name: 'Accept' });
  await expect(accept).toBeDisabled();
  const marks = page.locator('#draft-marks');
  await expect(marks).toContainText('compose.pkl:');
  await expect(marks).toContainText('read("\\(page).yaml")');
  check();
  await expect(accept).toBeEnabled();
  await expect(accept).toHaveAccessibleDescription(/found the stack file valid.*Nothing is deployed until you apply a plan/s);
  await expect(page.locator('#draft-now')).toContainText('now');
  const asks = page.locator('#draft-asks');
  await expect(asks).toContainText('Newly asks for');
  await expect(page.locator('#draft-plan')).toContainText('homepage-web');
  await asks.getByText('Newly asks for').click();
  await expect(asks).toContainText('/var/run/docker.sock');
  await expect(asks).toContainText('would pull with your saved login for registry.example.com');
  await expect(page.getByText('Secrets not on the host yet')).toBeVisible();
  await expect(page.getByLabel('Difference in compose.pkl')).toContainText('homepage-with-a-long-name:2.0.0');
  await fitsEverywhere(page, 'draft');
  await page.setViewportSize({ width: 390, height: 800 });
  await expect(accept).toBeInViewport();
  await expect(page.getByRole('button', { name: 'Discard' })).toBeInViewport();
  await page.setViewportSize({ width: 1440, height: 1000 });

  await accept.focus();
  await page.keyboard.press('Enter');
  await page.waitForURL(`**${stackPath('homepage')}?accepted=1`);
  const wrote = page.locator('#stack-agent-source');
  await expect(wrote).toContainText('until a person has applied its plan');
  await expect(wrote.getByRole('button', { name: 'Plan', exact: true })).toBeVisible();
  await expect(page.locator('#host-plan-button')).toBeFocused();
  await expect(page.getByRole('main')).toContainText('homepage-with-a-long-name');
  await fitsEverywhere(page, 'accepted');
  // A person's own Stop works meanwhile, without the files.
  await page.locator('#host-stop-button').focus();
  await page.keyboard.press('Enter');
  await expect(page.locator('#plan-result')).toContainText('An agent wrote this stack\'s files');
  await expect(page.locator('#plan-result')).toContainText('found the stack\'s containers by their labels');
  await fitsEverywhere(page, 'stop while held');
  // The other draft was made from the files before; Overview still says so.
  await page.getByRole('tab', { name: 'Overview' }).click();
  await expect(alert).toContainText('Draft to review');
  await alert.getByRole('link', { name: 'Review' }).click();
  await expect(page.locator('#draft-blocked')).toContainText('Cannot be accepted');
  await expect(page.getByRole('button', { name: 'Accept' })).toHaveCount(0);
});

test('What could not be checked or planned is said', async ({ page }) => {
  await signIn(page, stackPath('status'));
  // A check that gives nothing leaves the warnings, and says so beside the button.
  await page.route('**/drafts/*/review', route => route.abort());
  await page.locator('#stack-drafts').getByRole('link', { name: 'Review' }).click();
  const without = page.getByRole('button', { name: 'Accept without a check' });
  await expect(without).toBeEnabled();
  await expect(without).toHaveAccessibleDescription(/Not checked: Brine did not answer\./);
  await expect(page.locator('#draft-marks')).toContainText('"env:DILL_VAR_" + "TOKEN"');
  await fitsEverywhere(page, 'no-check');
  await page.unroute('**/drafts/*/review');
  await page.reload();
  await expect(page.locator('#draft-findings')).toContainText('The stack file is not valid');
  await expect(without).toHaveAccessibleDescription(/Not checked: the stack file is not valid\./);
  await expect(page.locator('#draft-marks')).toBeVisible();
  await fitsEverywhere(page, 'invalid');
  await page.getByRole('button', { name: 'Discard' }).click();
  const ask = page.getByRole('dialog');
  await expect(ask).toContainText('cannot be brought back');
  await ask.getByRole('button', { name: 'Discard draft' }).click();
  await page.waitForURL(`**${stackPath('status')}`);
  await expect(page.locator('#stack-drafts')).toHaveCount(0);

  await page.goto(`${root}/attention`);
  await page.getByRole('main').locator('a[href^="/drafts/"]').first().waitFor();
  const wiki = await page.getByRole('main').getByRole('row', { name: /wiki/ }).or(page.getByRole('listitem').filter({ hasText: 'wiki' })).first().locator('a[href^="/drafts/"]').first().getAttribute('href');
  await page.goto(root + wiki);
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Draft of a new stack: wiki');
  await expect(page.locator('#draft-not-planned')).toContainText('Not planned');
  await expect(page.locator('#draft-plan')).toHaveCount(0);
});

test('A draft with nothing to warn of has no warnings', async ({ page }) => {
  await signIn(page, '/attention');
  const journal = await page.getByRole('main').getByRole('row', { name: /journal/ }).or(page.getByRole('listitem').filter({ hasText: 'journal' })).first().locator('a[href^="/drafts/"]').first().getAttribute('href');
  await page.goto(root + journal);
  await expect(page.getByRole('button', { name: 'Accept', exact: true })).toBeEnabled();
  await expect(page.locator('#draft-accept-check')).toHaveText('The check found the stack file valid.');
  await expect(page.locator('#draft-warnings')).toHaveCount(0);
  await expect(page.locator('#draft-plan')).toContainText('journal-web');
  await fitsEverywhere(page, 'good');
});
