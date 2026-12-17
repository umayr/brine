const { test, expect } = require('@playwright/test');

const base = process.env.BRINE_DEPLOYED_FIXTURE_BASE_URL;
const password = process.env.BRINE_VISUAL_PASSWORD;

test.skip(!base, 'Deployed-revision fixture required');

let state;
test.beforeAll(async ({ browser }) => {
  if (!base) return;
  const context = await browser.newContext();
  const page = await context.newPage();
  await page.goto(new URL('/login', base).href);
  await page.getByLabel('Username').fill('admin');
  await page.getByLabel('Password').fill(password);
  await page.getByRole('button', { name: /sign in|log in/i }).click();
  await expect(page).toHaveURL(new URL('/', base).href);
  state = await context.storageState();
  await context.close();
});

async function open(browser, path, { theme, width }) {
  const context = await browser.newContext({ storageState: state, viewport: { width, height: 900 } });
  await context.addInitScript(value => localStorage.setItem('theme', value), theme);
  const page = await context.newPage();
  await page.goto(new URL(path, base).href);
  await expect(page.locator('html')).toHaveAttribute('data-theme', theme);
  return { page, context };
}

const noOverflow = async page => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);

// Each attempt keeps what Dill reported: outcome and effects are separate values,
// never merged into one word and never inferred from the Brine-side state.
const cases = [
  { stack: 'billing', action: 'restart', badge: /returned an error/i, summary: 'some changes were applied before it stopped', outcome: 'failed', effects: 'partial' },
  { stack: 'mailer', action: 'stop', badge: /outcome unknown/i, summary: 'the effects on the target are unknown', outcome: 'unknown', effects: 'unknown' },
  { stack: 'observability', action: 'restart', badge: /returned/i, summary: 'every attempted change was acknowledged', outcome: 'succeeded', effects: 'complete' },
];

for (const theme of ['dark', 'light']) {
  for (const width of [1440, 390]) {
    for (const c of cases) {
      test(`${c.stack} ${c.action} attempt shows Dill's outcome ${c.outcome} and effects ${c.effects} (${theme}, ${width}px)`, async ({ browser }) => {
        const { page, context } = await open(browser, `/stacks/${c.stack}/attempts`, { theme, width });
        const row = page.locator('tr.ui-row', { hasText: c.action }).first();
        await expect(row).toContainText(c.badge);
        await expect(row).toContainText(c.summary);
        const evidence = row.locator('xpath=following-sibling::tr[1]').locator('details');
        await evidence.locator('summary').click();
        await expect(evidence.locator('dt', { hasText: 'Dill outcome' }).locator('xpath=following-sibling::dd')).toHaveText(c.outcome);
        await expect(evidence.locator('dt', { hasText: 'Dill effects' }).locator('xpath=following-sibling::dd')).toHaveText(c.effects);
        await expect(evidence.locator('dt', { hasText: 'Dill operation ID' }).locator('xpath=following-sibling::dd')).toHaveText(/^op_[0-9a-f]{32}$/);
        await noOverflow(page);
        await context.close();
      });
    }
  }
}

test('the unknown attempt is not shown as a failure or a success on the stack page', async ({ browser }) => {
  const { page, context } = await open(browser, '/stacks/mailer', { theme: 'dark', width: 1440 });
  await expect(page.locator('#stack-deployed')).toHaveAttribute('data-deployed', 'unknown');
  await context.close();
});
