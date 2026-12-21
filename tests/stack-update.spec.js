const { test, expect } = require('@playwright/test');

// A stack on this machine. The server's answer to Plan is scripted here; what
// it renders is checked by the Go tests.
const base = process.env.BRINE_LOCAL_DEPLOY_BASE_URL;

for (const theme of ['dark', 'light']) {
  for (const width of [390, 1440]) {
    test(`Update is visible and plans an update (${theme}, ${width}px)`, async ({ page }) => {
      await page.setViewportSize({ width, height: 900 });
      await page.addInitScript(value => localStorage.setItem('theme', value), theme);
      let sent;
      await page.route('**/web/stacks/media/host/plan', route => {
        sent = route.request().postData();
        return route.fulfill({ contentType: 'text/html', body: '<p>Synthetic review</p>' });
      });
      await page.goto(`${base}/stacks/media`);
      const update = page.getByRole('group', { name: 'Stack actions' }).getByRole('button', { name: 'Update', exact: true });
      await expect(update).toBeInViewport();
      expect(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)).toBeLessThanOrEqual(0);
      await update.click();
      await expect(page.locator('#plan-result')).toHaveText('Synthetic review');
      await expect(page.getByRole('tab', { name: 'Plan', exact: true })).toHaveAttribute('aria-selected', 'true');
      expect(sent).toBe('action=update');
    });
  }
}
