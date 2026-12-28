const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');
const base = process.env.BRINE_FIXTURE_BASE_URL;
const resource = stackPath('observability');

const notDeleted = 'The containers were not removed (stack_busy). Nothing was sent and the stack was not deleted.';
// A host stack's refusal is the same fixed shape, with its own words.
const hostRemains = '1 of this stack\'s containers remain on alpha. Nothing was deleted. Use Teardown on the stack page to remove them through the host\'s own review.';

for (const scenario of ['network loss', 'HTTP failure', 'unexpected HTML success', 'confirmed deletion', 'removal by labels', 'coded refusal', 'host containers remain']) {
  test(`stack detail Delete reports ${scenario} without replay`, async ({ page }) => {
    let posts = 0, started, release;
    const begun = new Promise(resolve => { started = resolve; });
    const held = new Promise(resolve => { release = resolve; });
    const errors = [];
    page.on('pageerror', err => errors.push(err.message));
    await page.route(`**/api${resource}`, async route => {
      expect(route.request().method()).toBe('DELETE');
      // The typed name goes with the request: the server checks it again.
      expect(route.request().postDataJSON()).toEqual({ remove_containers: true, confirm: 'observability' });
      posts++;
      started();
      await held;
      if (scenario === 'network loss') return route.abort();
      if (scenario === 'HTTP failure') return route.fulfill({ status: 502, body: 'Synthetic diagnostic' });
      if (scenario === 'unexpected HTML success') return route.fulfill({ status: 200, contentType: 'text/html', body: '<div>Unexpected HTML</div>' });
      if (scenario === 'removal by labels') return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ deleted: 'observability', containers: 'stopped by labels, recipe unreadable' }) });
      if (scenario === 'coded refusal') return route.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: notDeleted, code: 'not_deleted' }) });
      if (scenario === 'host containers remain') return route.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: hostRemains, code: 'not_deleted' }) });
      return route.fulfill({ status: 204 });
    });
    await page.goto(new URL(resource, base).href);
    const remove = page.getByRole('button', { name: 'Delete', exact: true });
    const deploy = page.locator('#host-plan-button');
    await remove.focus();
    await page.keyboard.press('Enter');
    const name = page.locator('#modal-name');
    await expect(name).toBeFocused();
    await name.fill('not-the-stack');
    await page.keyboard.press('Enter');
    await expect(page.getByText('That is not the stack name. Nothing was changed.')).toBeVisible();
    expect(posts).toBe(0);
    // Cancel gives the focus back to the button that asked.
    await page.keyboard.press('Escape');
    await expect(remove).toBeFocused();
    await page.keyboard.press('Enter');
    await name.fill('observability');
    await page.keyboard.press('Enter');
    await begun;
    const status = page.getByRole('status').and(page.locator('#stack-delete-result'));
    await expect(status).toHaveText('Deleting stack…');
    await expect(remove).toBeDisabled();
    await expect(deploy).toBeDisabled();
    await remove.evaluate(el => el.click());
    release();
    if (scenario === 'confirmed deletion') {
      await expect(page).toHaveURL(new URL('/stacks', base).href);
      // Arriving from the deleted stack's page: said, and the focus is in the page.
      await expect(page.locator('#main-content')).toBeFocused();
      await expect(page.locator('#toasts')).toContainText('Deleted observability');
    } else if (scenario === 'removal by labels') {
      // Deleted, and the page says how before leaving.
      await expect(status).toContainText('Deleted. Containers stopped by labels, recipe unreadable.');
      await expect(status.getByRole('link', { name: 'Back to stacks' })).toHaveAttribute('href', '/stacks');
      await expect(page).toHaveURL(new URL(resource, base).href);
    } else if (scenario === 'coded refusal' || scenario === 'host containers remain') {
      // Brine's fixed answer is shown; the stack stays and can be tried again.
      await expect(status).toHaveText(scenario === 'coded refusal' ? notDeleted : hostRemains);
      await expect(page).toHaveURL(new URL(resource, base).href);
      await expect(remove).toBeEnabled();
      await expect(deploy).toBeEnabled();
      await expect(remove).toBeFocused();
    } else {
      await expect(status).toContainText('Delete could not be confirmed');
      await expect(status).toContainText('Check stack inventory and inspect containers before retrying');
      await expect(status).not.toContainText(/Synthetic diagnostic|Unexpected HTML/);
      await expect(page).toHaveURL(new URL(resource, base).href);
      await expect(remove).toBeEnabled();
      await expect(deploy).toBeEnabled();
      await expect(remove).toBeFocused();
    }
    expect(posts).toBe(1);
    expect(errors).toEqual([]);
  });
}
