const fs = require('node:fs');
const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

const base = process.env.BRINE_USED_BY_BASE_URL;
const container = id => `/containers/${id.padEnd(32, '0')}`;
const tab = (page, file) => page.locator(`.pk-tab[data-file="${file}"]`);
const line = page => page.locator('#stack-used-by [data-used-file]:visible');
const text = page => page.locator('.pk-panel:not([hidden])');

for (const [width, height] of [[1440, 900], [390, 844]]) {
  for (const theme of ['light', 'dark']) {
    test(`the line above a file names who uses it, ${width} px, ${theme}`, async ({ page }) => {
      await page.setViewportSize({ width, height });
      await page.addInitScript(mode => localStorage.setItem('theme', mode), theme);
      let asked = 0;
      let release;
      const held = new Promise(resolve => { release = resolve; });
      await page.route('**/used-by', async route => { asked++; await held; await route.continue(); });

      await page.goto(base + stackPath('monitoring'));
      await expect(page.locator('#stack-containers')).toBeVisible();
      expect(asked).toBe(0);
      await page.locator('#tab-Compose').click();
      await tab(page, 'prometheus.yml').click();
      // The text does not move when the line arrives.
      const before = await text(page).boundingBox();
      release();
      await expect(line(page)).toHaveText('Used by prometheus, job cleanup');
      expect((await text(page).boundingBox()).y).toBe(before.y);
      if (process.env.BRINE_SHOTS) {
        fs.mkdirSync(process.env.BRINE_SHOTS, { recursive: true });
        await page.screenshot({ path: `${process.env.BRINE_SHOTS}/used-by-${width}-${theme}.png` });
      }

      await tab(page, 'rules.yml').click();
      await expect(line(page)).toHaveText('Used by grafana, prometheus');
      await tab(page, 'alertmanager.yml').click();
      await expect(line(page)).toHaveText('Used by alertmanager');
      await expect(line(page).locator('a')).toHaveCount(0);
      await tab(page, 'defaults.pkl').click();
      await expect(line(page)).toHaveText('Used by compose.pkl');
      // Nothing is said of the entrypoint, or that a file is not used.
      for (const file of ['compose.pkl', 'old-rules.yml']) {
        await tab(page, file).click();
        await expect(text(page)).toHaveAttribute('data-file', file);
        await expect(line(page)).toHaveCount(0);
      }
      expect(asked).toBe(1);
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);

      // By keyboard: one container leads to it, several to the Overview.
      await tab(page, 'rules.yml').focus();
      await page.keyboard.press('Enter');
      const several = line(page).getByRole('link', { name: 'grafana' });
      await expect(several).toHaveAttribute('href', `${stackPath('monitoring')}?tab=overview`);
      await several.focus();
      await page.keyboard.press('Enter');
      await expect(page.locator('#tab-Overview')).toHaveAttribute('aria-selected', 'true');
      await page.locator('#tab-Compose').click();
      await tab(page, 'prometheus.yml').click();
      const one = line(page).getByRole('link', { name: 'prometheus' });
      await expect(one).toHaveAttribute('href', container('ab1'));
      await one.focus();
      await page.keyboard.press('Enter');
      await expect(page).toHaveURL(base + container('ab1'));
    });
  }
}
