const { test, expect } = require('@playwright/test');
const { stackPath, webStackPath } = require('./helpers/stack.cjs');

const base = process.env.BRINE_LOCAL_DEPLOY_BASE_URL;
test.skip(!base, 'Requires the local deploy fixture');

const actions = page => page.getByRole('group', { name: 'Stack actions' });
const button = (page, name) => actions(page).getByRole('button', { name, exact: true });
// The page is told a state as an inventory read tells it.
const observe = (page, total, up) => page.evaluate(([total, up]) => {
  const span = total === null ? '<span data-observed>state unknown</span>' : `<span data-observed data-total="${total}" data-up="${up}">x</span>`;
  document.getElementById('stack-state').innerHTML = span;
}, [total, up]);

test('actions that cannot do anything are off and say why, only when the state is known', async ({ page }) => {
  // A container read would put the fixture's own state back.
  await page.route(`**${webStackPath('observability')}/containers`, route => route.fulfill({ contentType: 'text/html', body: '' }));
  await page.goto(`${base}${stackPath('observability')}`);
  await expect(button(page, 'Start')).toBeVisible();
  // The server's own state reaches the script.
  await expect(page.locator('#stack-state [data-observed]')).toHaveAttribute('data-total', /^\d+$/);

  await observe(page, 2, 2);
  await expect(button(page, 'Start')).toHaveAttribute('aria-disabled', 'true');
  await expect(button(page, 'Start')).toHaveAttribute('data-tip', 'Every container is already running.');
  for (const name of ['Stop', 'Restart', 'Down']) await expect(button(page, name)).not.toHaveAttribute('aria-disabled');

  await observe(page, 0, 0);
  for (const name of ['Start', 'Stop', 'Restart', 'Down']) {
    await expect(button(page, name)).toBeVisible();
    await expect(button(page, name)).toHaveAttribute('aria-disabled', 'true');
  }
  // By keyboard: it can be reached, says why and sends nothing.
  let sent = 0;
  page.on('request', request => { if (request.url().includes('/host/plan')) sent++; });
  await button(page, 'Stop').focus();
  await expect(button(page, 'Stop')).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(page.locator('#toasts')).toContainText('Nothing to stop: this stack has no containers.');
  expect(sent).toBe(0);

  // A part of the stack running, and a state that is not known, leave all on.
  for (const [total, up] of [[2, 1], [null, null]]) {
    await observe(page, total, up);
    for (const name of ['Start', 'Stop', 'Restart', 'Down']) await expect(button(page, name)).not.toHaveAttribute('aria-disabled');
  }
  await button(page, 'Stop').click();
  await expect.poll(() => sent).toBe(1);
});
