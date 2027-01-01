const { defineConfig } = require('@playwright/test');
const { neededServers } = require('./tests/helpers/needed-servers.cjs');
const { testPort, testURL } = require('./tests/helpers/ports.cjs');
const { startTogether } = require('./tests/helpers/start-servers.cjs');

// Ports are BRINE_TEST_PORT_BASE (default 18000) plus the offset given here, so
// two checkouts can run the suite at once with different bases. Specs read every
// URL from the variables set below.
const externalFixture = process.env.BRINE_FIXTURE_BASE_URL;
const managedAuth = !process.env.BRINE_VISUAL_BASE_URL && !process.env.BRINE_VISUAL_PASSWORD;
process.env.BRINE_FIXTURE_BASE_URL ||= testURL(82);
if (managedAuth) {
  process.env.BRINE_VISUAL_BASE_URL = testURL(83);
  process.env.BRINE_VISUAL_PASSWORD = 'fixture-only-not-a-secret';
  process.env.BRINE_WEBHOOK_FIXTURE_BASE_URL = testURL(86);
  process.env.BRINE_STACK_BACKUPS_BASE_URL = testURL(98);
  process.env.BRINE_BACKUP_OK_BASE_URL = testURL(91);
  process.env.BRINE_BACKUP_FAILING_BASE_URL = testURL(92);
  process.env.BRINE_BACKUP_UNREADABLE_BASE_URL = testURL(93);
  process.env.BRINE_DEPLOYED_FIXTURE_BASE_URL ||= testURL(141);
  process.env.BRINE_ACTIVITY_FIXTURE_BASE_URL ||= testURL(150);
  process.env.BRINE_ACTIVITY_UNREADABLE_BASE_URL ||= testURL(152);
  process.env.BRINE_HOSTS_FIXTURE_BASE_URL ||= testURL(260);
  process.env.BRINE_HOSTS_HISTORY_BASE_URL ||= testURL(263);
  process.env.BRINE_HOSTS_CONTAINERS_BASE_URL ||= testURL(270);
  process.env.BRINE_HOSTS_INVENTORY_BASE_URL ||= testURL(273);
  process.env.BRINE_HOSTS_ATTENTION_BASE_URL ||= testURL(276);
  process.env.BRINE_ROUTINES_BASE_URL ||= testURL(279);
  process.env.BRINE_MOVES_BASE_URL ||= testURL(282);
  process.env.BRINE_UPGRADES_BASE_URL ||= testURL(285);
  process.env.BRINE_MANAGED_SECRETS_BASE_URL ||= testURL(161);
  process.env.BRINE_PROVIDERS_BASE_URL ||= testURL(163);
}
process.env.BRINE_AUDIT_DOWN_BASE_URL ||= testURL(90);
process.env.BRINE_JOBS_BASE_URL ||= testURL(170);
process.env.BRINE_HIDDEN_BASE_URL ||= testURL(172);
process.env.BRINE_BIG_FIXTURE_BASE_URL ||= testURL(87);
process.env.BRINE_DOWN_FIXTURE_BASE_URL ||= testURL(88);
process.env.BRINE_LOCAL_DEPLOY_BASE_URL ||= testURL(94);
process.env.BRINE_UPDATE_BASE_URL ||= testURL(95);
process.env.BRINE_ROLLBACK_BASE_URL ||= testURL(96);
process.env.BRINE_VERSIONS_BASE_URL ||= testURL(133);
process.env.BRINE_BOUND_FILES_BASE_URL ||= testURL(136);
process.env.BRINE_IMAGE_UPDATES_BASE_URL ||= testURL(134);
process.env.BRINE_USED_BY_BASE_URL ||= testURL(135);
process.env.BRINE_RECIPES_BASE_URL ||= testURL(97);
process.env.BRINE_AGENTS_BASE_URL ||= testURL(99);
process.env.BRINE_BRING_BASE_URL ||= testURL(100);
process.env.BRINE_BRING_SEVERAL_BASE_URL ||= testURL(118);
process.env.BRINE_FIRST_BASE_URL ||= testURL(103);
process.env.BRINE_NEWER_BASE_URL ||= testURL(102);
process.env.BRINE_FILES_BASE_URL ||= testURL(116);
// By name: a passkey belongs to one, never to a number.
process.env.BRINE_FACTORS_BASE_URL ||= testURL(130).replace('127.0.0.1', 'localhost');
process.env.BRINE_PEOPLE_BASE_URL ||= testURL(137);
process.env.BRINE_PROPOSE_BASE_URL ||= testURL(138);
process.env.BRINE_CREDENTIAL_FIXTURE_PORT ||=String(testPort(85));

const server = (command, offset, path = '/login') => ({ command: `${command} --port ${testPort(offset)}`, url: testURL(offset, path) });
const fixture = (flags, offset, path) => server(['go run ./cmd/brine-fixture', flags].filter(Boolean).join(' '), offset, path);
const hosts = (flags, offset) => server(['go run ./cmd/brine-fixture-hosts', flags].filter(Boolean).join(' '), offset);

module.exports = defineConfig(startTogether({
  testDir: './tests',
  testMatch: '**/*.spec.js',
  webServer: neededServers([
    fixture('--synthetic-big-stack', 87, ''),
    fixture('--synthetic-local-deploys', 94, ''),
    fixture('--auth --synthetic-local-deploys', 95),
    fixture('--synthetic-rollback', 96),
    fixture('--synthetic-recipes', 97, ''),
    fixture('--synthetic-agents', 99),
    fixture('--scenario compose --synthetic-local-deploys --synthetic-recipes', 100, ''),
    // Its own: it saves settings, which take a signed-in browser.
    fixture('--auth --scenario compose --synthetic-local-deploys --synthetic-recipes', 118),
    // Its own: it has no stacks.
    fixture('--auth --no-stacks --scenario compose --synthetic-local-deploys --synthetic-recipes', 103),
    // Its own: it adds a catalog, and accepting takes a signed-in browser.
    fixture('--auth --synthetic-recipes', 102),
    // Its own: it opens the stacks' data, which takes a signed-in browser.
    fixture('--auth --synthetic-local-deploys', 116),
    // Its own: it makes and removes networks.
    fixture('--auth --synthetic-local-deploys --synthetic-networks', 131),
    // Its own: it saves and restores a stack's files.
    fixture('--synthetic-rollback --synthetic-versions', 133),
    // Its own: a deploy by another spec forgets what an image check found.
    fixture('--synthetic-rollback', 134),
    // Its own: a stack whose files are used, for the line above a file's text.
    fixture('--synthetic-used-by', 135, ''),
    // Its own: a stack whose bound files changed since it was deployed.
    fixture('--synthetic-rollback --synthetic-bound-files', 136),
    fixture('--synthetic-factors', 130),
    // Its own: a provider is on, and the access of its people is changed.
    fixture('--synthetic-people', 137),
    // Its own: a person is given a level there, proposes and is accepted.
    fixture('--synthetic-people', 138),
    fixture('--scenario unavailable', 88, ''),
    fixture('--auth --audit-state unavailable', 90),
    // Its own: jobs are run and stopped, which takes a signed-in browser.
    fixture('--auth --synthetic-local-deploys --synthetic-jobs', 170),
    // Its own: messages are hidden, which the others count.
    fixture('--synthetic-webhooks --synthetic-stack-jobs --synthetic-big-stack', 172),
    ...(process.env.BRINE_CREDENTIAL_FIXTURE_DIR ? [{ command: 'bash scripts/credential-browser-fixture.sh', url: `http://127.0.0.1:${process.env.BRINE_CREDENTIAL_FIXTURE_PORT}/login` }] : []),
    ...(!externalFixture ? [fixture('', 82, '')] : []),
    ...(managedAuth ? [
      hosts('', 260),
      hosts('--history', 263),
      hosts('--containers', 270),
      hosts('--containers', 273),
      hosts('--containers', 276),
      hosts('--containers --routines', 279),
      hosts('--moves', 282),
      hosts('--upgrades', 285),
      fixture('--synthetic-managed-secrets --synthetic-recipes', 161),
      fixture('--auth --synthetic-managed-secrets --synthetic-providers --synthetic-recipes', 163),
      fixture('--synthetic-activity', 150),
      fixture('--synthetic-activity --activity-mode unreadable', 152),
      ...[['ok', 91], ['failing', 92], ['unreadable', 93]].map(([mode, offset]) => fixture(`--synthetic-backup ${mode}`, offset)),
      fixture('--synthetic-deployed --scenario busy', 141),
      fixture('--synthetic-webhooks', 86),
      // Its own, so its schedules do not appear in the webhook checks.
      fixture('--synthetic-webhooks --synthetic-stack-jobs', 98),
      fixture('--auth', 83),
    ] : []),
  ], process.argv.slice(2), testPort(0)),
  use: {
    browserName: 'chromium',
    ...(process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH
      ? { launchOptions: { executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH } }
      : {}),
  },
}));
