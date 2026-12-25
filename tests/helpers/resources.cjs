'use strict';
const { expect } = require('@playwright/test');

// What Networks & volumes says of a network and a volume that a container uses,
// and of two that nothing uses. scripts/ci-container-attachments.cjs expects the
// same of a real engine, before a release only: a page that changes fails here
// first, on the pull request.
async function expectResources(page, { container, network, volume, unusedNetwork, unusedVolume }) {
  const networks = page.getByRole('table', { name: 'Networks' });
  const volumes = page.getByRole('table', { name: 'Volumes' });
  // By the resource's own name: a container's can be the same.
  const networkRow = name => networks.getByRole('row').filter({ has: page.getByRole('rowheader').filter({ has: page.getByText(name, { exact: true }) }) });
  const volumeRow = name => volumes.getByRole('row').filter({ has: page.getByRole('rowheader', { name, exact: true }) });
  for (const [used, unused, containers] of [
    [networkRow(network), networkRow(unusedNetwork), 2],
    [volumeRow(volume), volumeRow(unusedVolume), 1],
  ]) {
    await expect(used.locator('td').nth(containers)).toHaveText(container);
    await expect(used).toContainText('Not flagged');
    await expect(unused).toContainText('Unused candidate');
  }
  // Only a network that nothing uses can be removed.
  const removes = page.getByRole('button', { name: /prune|remove|delete/i });
  await expect(removes).toHaveCount(1);
  await expect(removes).toHaveAccessibleName(`Remove network ${unusedNetwork}`);
}

module.exports = { expectResources };
