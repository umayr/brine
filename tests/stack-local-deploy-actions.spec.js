const { test, expect } = require('@playwright/test');
// Stacks on this machine deploy through Brine's own agent here, so the page has
// the agent's Plan and no Deploy button.
const base = process.env.BRINE_LOCAL_DEPLOY_BASE_URL;

test('with local deploys on, Delete sends the typed name and leaves the page', async ({ page }) => {
  const errors = [];
  page.on('pageerror', err => errors.push(err.message));
  let posts = 0, release;
  const held = new Promise(resolve => { release = resolve; });
  await page.route('**/api/stacks/observability', async route => {
    expect(route.request().method()).toBe('DELETE');
    expect(route.request().postDataJSON()).toEqual({ remove_containers: true, confirm: 'observability' });
    posts++;
    await held;
    return route.fulfill({ status: 204 });
  });
  await page.goto(new URL('/stacks/observability', base).href);
  await expect(page.locator('#deploy-button')).toHaveCount(0);
  const plan = page.locator('#host-plan-button');
  await expect(plan).toBeVisible();
  const remove = page.getByRole('button', { name: 'Delete', exact: true });

  page.once('dialog', dialog => dialog.accept('not-the-stack'));
  await remove.click();
  await expect(page.getByText('Confirmation did not match the stack name')).toBeVisible();
  expect(posts).toBe(0);

  page.once('dialog', dialog => dialog.accept('observability'));
  await remove.click();
  const status = page.locator('#stack-delete-result');
  await expect(status).toHaveText('Deleting stack…');
  // Every stack action is held while the delete runs, the agent's Plan too.
  await expect(remove).toBeDisabled();
  await expect(plan).toBeDisabled();
  release();
  await expect(page).toHaveURL(new URL('/stacks', base).href);
  expect(posts).toBe(1);
  expect(errors).toEqual([]);
});

test('with local deploys on, Git push runs and lets the stack actions go', async ({ page }) => {
  const errors = [];
  page.on('pageerror', err => errors.push(err.message));
  let posts = 0;
  await page.route('**/api/stacks/repo/git/push', route => {
    expect(route.request().method()).toBe('POST');
    expect(route.request().postDataJSON()).toEqual({ message: 'Synthetic commit' });
    posts++;
    return route.fulfill({ contentType: 'text/plain', body: '[brine:done] git push complete\n' });
  });
  await page.goto(new URL('/stacks/repo', base).href);
  await expect(page.locator('#deploy-button')).toHaveCount(0);
  await page.getByRole('button', { name: 'Push staged changes', exact: true }).click();
  const dialog = page.getByRole('dialog', { name: 'Push changes' });
  await dialog.getByRole('textbox', { name: 'Commit message' }).fill('Synthetic commit');
  await dialog.getByRole('button', { name: 'Push', exact: true }).click();
  await expect(page.locator('#action-status')).toHaveText('complete');
  // Released afterwards: Delete and the agent's Plan can be used again.
  await expect(page.getByRole('button', { name: 'Delete', exact: true })).toBeEnabled();
  await expect(page.locator('#host-plan-button')).toBeEnabled();
  expect(posts).toBe(1);
  expect(errors).toEqual([]);
});
