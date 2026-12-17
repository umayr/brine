const { test, expect } = require('@playwright/test');
const { execFileSync } = require('child_process');
const fs = require('fs');
const os = require('os');
const path = require('path');

// Renders the real deployment template (Go handler fixture, no live target).
const cases = [
  ['refused-stale', 'STALE_REVIEW', 'Review is out of date. Nothing was started. Review again.'],
  ['refused-unavailable', 'REVIEW_UNAVAILABLE', 'The agent could not reproduce the review. Nothing was started. Review again.'],
  ['refused-ineligible', 'NOT_ELIGIBLE', 'This stack is not eligible for that operation on the target. Nothing was started. Review again.'],
];

test('coded refusals read as not admitted at 390px in both themes', async ({ page }) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'brine-refusal-'));
  try {
    execFileSync('go', ['test', './internal/remoteui', '-run', '^TestDeploymentStatusBrowserFixture$', '-count=1'], { env: { ...process.env, BRINE_DEPLOYMENT_STATUS_FIXTURE: dir } });
    await page.route('http://remote.test/**', route => route.fulfill({ contentType: 'text/html', path: path.join(dir, new URL(route.request().url()).searchParams.get('page') + '.html') }));
    await page.setViewportSize({ width: 390, height: 800 });
    for (const scheme of ['dark', 'light']) {
      await page.emulateMedia({ colorScheme: scheme });
      for (const [name, code, message] of cases) {
        await page.goto(`http://remote.test/remote/deployment?page=${name}`);
        const alert = page.getByRole('alert');
        await expect(alert).toHaveText(message);
        await expect(alert).toHaveAttribute('data-not-admitted', code);
        await expect(alert).toBeVisible();
        // Not shown as unknown, running, failed or successful.
        const body = await page.locator('body').innerText();
        expect(body).not.toMatch(/State (unknown|running|succeeded|failed)|Operation not confirmed|No retry was sent/);
        expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
      }
    }
  } finally { fs.rmSync(dir, { recursive: true, force: true }); }
});
