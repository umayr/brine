'use strict';
const { expect } = require('@playwright/test');

// What the Networks and Volumes tabs say of a network and a volume that a container uses,
// and of two that nothing uses. scripts/ci-container-attachments.cjs expects the
// same of a real engine, before a release only: a page that changes fails here
// first, on the pull request. The page starts, and ends, on Networks.
async function expectResources(page, { container, network, volume, unusedNetwork, unusedVolume }) {
  // By the resource's own name: a container's can be the same.
  const line = (list, name) => page.getByRole('region', { name: list }).locator('li[data-row]', { has: page.locator('.ui-lines-says b', { hasText: new RegExp(`^${name}$`) }) });
  const tab = name => page.getByRole('navigation', { name: 'Resources' }).getByRole('link', { name, exact: true }).click();
  for (const [list, used, unused] of [['Volumes', volume, unusedVolume], ['Networks', network, unusedNetwork]]) {
    await tab(list);
    await expect(line(list, used).locator('.ui-word')).toHaveCount(0);
    await line(list, used).locator('.ui-opens-row').click();
    await expect(line(list, used).locator('.ui-lines-more')).toContainText(container);
    await expect(line(list, unused).locator('.ui-word')).toHaveText('probably unused');
  }
  // Only a network that nothing uses can be removed. A narrow screen shows a
  // row's actions once it is open, so the hidden ones are counted too. A control
  // starts with its verb; a row's own button can carry one in the resource's name.
  await line('Networks', unusedNetwork).locator('.ui-opens-row').click();
  const removes = page.locator('main').getByRole('button', { name: /^(prune|remove|delete)\b/i, includeHidden: true });
  await expect(removes).toHaveCount(1);
  await expect(removes).toBeVisible();
  await expect(removes).toHaveAccessibleName(`Remove network ${unusedNetwork}`);
}

module.exports = { expectResources };
