const { defineConfig } = require('@playwright/test');

const externalFixture = process.env.BRINE_FIXTURE_BASE_URL;
const managedAuth = !process.env.BRINE_VISUAL_BASE_URL && !process.env.BRINE_VISUAL_PASSWORD;
process.env.BRINE_FIXTURE_BASE_URL ||= 'http://127.0.0.1:18082';
if (managedAuth) {
  process.env.BRINE_VISUAL_BASE_URL = 'http://127.0.0.1:18083';
  process.env.BRINE_VISUAL_PASSWORD = 'fixture-only-not-a-secret';
  process.env.BRINE_STAGING_BASE_URL = 'http://127.0.0.1:18084';
  process.env.BRINE_WEBHOOK_FIXTURE_BASE_URL = 'http://127.0.0.1:18086';
  process.env.BRINE_RETIRED_FIXTURE_BASE_URL = 'http://127.0.0.1:18131';
  process.env.BRINE_BACKUP_OK_BASE_URL = 'http://127.0.0.1:18091';
  process.env.BRINE_BACKUP_FAILING_BASE_URL = 'http://127.0.0.1:18092';
  process.env.BRINE_BACKUP_UNREADABLE_BASE_URL = 'http://127.0.0.1:18093';
  process.env.BRINE_DEPLOYED_FIXTURE_BASE_URL ||= 'http://127.0.0.1:18141';
  process.env.BRINE_ACTIVITY_FIXTURE_BASE_URL ||= 'http://127.0.0.1:18150';
  process.env.BRINE_ACTIVITY_OFF_BASE_URL ||= 'http://127.0.0.1:18151';
  process.env.BRINE_ACTIVITY_UNREADABLE_BASE_URL ||= 'http://127.0.0.1:18152';
  process.env.BRINE_HOSTS_FIXTURE_BASE_URL ||= 'http://127.0.0.1:18260';
  process.env.BRINE_HOSTS_HISTORY_BASE_URL ||= 'http://127.0.0.1:18263';
  process.env.BRINE_HOSTS_CONTAINERS_BASE_URL ||= 'http://127.0.0.1:18270';
  process.env.BRINE_HOSTS_INVENTORY_BASE_URL ||= 'http://127.0.0.1:18273';
  process.env.BRINE_HOSTS_ATTENTION_BASE_URL ||= 'http://127.0.0.1:18276';
  process.env.BRINE_MANAGED_SECRETS_BASE_URL ||= 'http://127.0.0.1:18161';
}
process.env.BRINE_AUDIT_FULL_BASE_URL ||= 'http://127.0.0.1:18089';
process.env.BRINE_AUDIT_DOWN_BASE_URL ||= 'http://127.0.0.1:18090';
process.env.BRINE_BIG_FIXTURE_BASE_URL ||= 'http://127.0.0.1:18087';
process.env.BRINE_DOWN_FIXTURE_BASE_URL ||= 'http://127.0.0.1:18088';
process.env.BRINE_LOCAL_DEPLOY_BASE_URL ||= 'http://127.0.0.1:18094';
const syntheticFixture = (flag, port) => ({ command: `go run ./cmd/brine-fixture ${flag} --port ${port}`, url: `http://127.0.0.1:${port}`, reuseExistingServer: false, gracefulShutdown: { signal: 'SIGTERM', timeout: 5000 }, timeout: 120000 });

module.exports = defineConfig({
  testDir: './tests',
  testMatch: '**/*.spec.js',
  webServer: [
    syntheticFixture('--synthetic-big-stack', 18087),
    syntheticFixture('--synthetic-local-deploys', 18094),
    syntheticFixture('--scenario unavailable', 18088),
    { ...syntheticFixture('--auth --audit-state near-full', 18089), url: 'http://127.0.0.1:18089/login' },
    { ...syntheticFixture('--auth --audit-state unavailable', 18090), url: 'http://127.0.0.1:18090/login' },
    ...(process.env.BRINE_CREDENTIAL_FIXTURE_DIR ? [{ command: 'bash scripts/credential-browser-fixture.sh', url: `http://127.0.0.1:${process.env.BRINE_CREDENTIAL_FIXTURE_PORT || 18085}/login`, reuseExistingServer: false, gracefulShutdown: { signal: 'SIGTERM', timeout: 5000 }, timeout: 120000 }] : []),
    ...(!externalFixture ? [{ command: 'go run ./cmd/brine-fixture --port 18082', url: 'http://127.0.0.1:18082', reuseExistingServer: false, gracefulShutdown: { signal: 'SIGTERM', timeout: 5000 }, timeout: 120000 }] : []),
    ...(managedAuth ? [{ command: 'go run ./cmd/brine-fixture-hosts --port 18260', url: 'http://127.0.0.1:18260/login', reuseExistingServer: false, gracefulShutdown: { signal: 'SIGTERM', timeout: 5000 }, timeout: 120000 }, { command: 'go run ./cmd/brine-fixture-hosts --history --port 18263', url: 'http://127.0.0.1:18263/login', reuseExistingServer: false, gracefulShutdown: { signal: 'SIGTERM', timeout: 5000 }, timeout: 120000 }, { command: 'go run ./cmd/brine-fixture-hosts --containers --port 18270', url: 'http://127.0.0.1:18270/login', reuseExistingServer: false, gracefulShutdown: { signal: 'SIGTERM', timeout: 5000 }, timeout: 120000 }, { command: 'go run ./cmd/brine-fixture-hosts --containers --port 18273', url: 'http://127.0.0.1:18273/login', reuseExistingServer: false, gracefulShutdown: { signal: 'SIGTERM', timeout: 5000 }, timeout: 120000 }, { command: 'go run ./cmd/brine-fixture-hosts --containers --port 18276', url: 'http://127.0.0.1:18276/login', reuseExistingServer: false, gracefulShutdown: { signal: 'SIGTERM', timeout: 5000 }, timeout: 120000 }, { command: 'go run ./cmd/brine-fixture --synthetic-managed-secrets --port 18161', url: 'http://127.0.0.1:18161/login', reuseExistingServer: false, gracefulShutdown: { signal: 'SIGTERM', timeout: 5000 }, timeout: 120000 }, { command: 'go run ./cmd/brine-fixture --synthetic-activity --port 18150', url: 'http://127.0.0.1:18150/login', reuseExistingServer: false, gracefulShutdown: { signal: 'SIGTERM', timeout: 5000 }, timeout: 120000 }, { command: 'go run ./cmd/brine-fixture --synthetic-activity --activity-mode deploys-off --port 18151', url: 'http://127.0.0.1:18151/login', reuseExistingServer: false, gracefulShutdown: { signal: 'SIGTERM', timeout: 5000 }, timeout: 120000 }, { command: 'go run ./cmd/brine-fixture --synthetic-activity --activity-mode unreadable --port 18152', url: 'http://127.0.0.1:18152/login', reuseExistingServer: false, gracefulShutdown: { signal: 'SIGTERM', timeout: 5000 }, timeout: 120000 }, ...[['ok', 18091], ['failing', 18092], ['unreadable', 18093]].map(([mode, port]) => ({ command: `go run ./cmd/brine-fixture --synthetic-backup ${mode} --port ${port}`, url: `http://127.0.0.1:${port}/login`, reuseExistingServer: false, gracefulShutdown: { signal: 'SIGTERM', timeout: 5000 }, timeout: 120000 })), { command: 'go run ./cmd/brine-fixture --synthetic-deployed --scenario busy --port 18141', url: 'http://127.0.0.1:18141/login', reuseExistingServer: false, gracefulShutdown: { signal: 'SIGTERM', timeout: 5000 }, timeout: 120000 }, { command: 'go run ./cmd/brine-fixture --synthetic-retired --port 18131', url: 'http://127.0.0.1:18131/login', reuseExistingServer: false, gracefulShutdown: { signal: 'SIGTERM', timeout: 5000 }, timeout: 120000 }, { command: 'go run ./cmd/brine-fixture --synthetic-webhooks --port 18086', url: 'http://127.0.0.1:18086/login', reuseExistingServer: false, gracefulShutdown: { signal: 'SIGTERM', timeout: 5000 }, timeout: 120000 }, { command: 'go run ./cmd/brine-fixture --auth --port 18083', url: 'http://127.0.0.1:18083/login', reuseExistingServer: false, gracefulShutdown: { signal: 'SIGTERM', timeout: 5000 }, timeout: 120000 }, { command: 'go run ./cmd/brine-fixture --synthetic-staging --port 18084', url: 'http://127.0.0.1:18084/login', reuseExistingServer: false, gracefulShutdown: { signal: 'SIGTERM', timeout: 5000 }, timeout: 120000 }] : []),
  ],
  use: {
    browserName: 'chromium',
    ...(process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH
      ? { launchOptions: { executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH } }
      : {}),
  },
});
