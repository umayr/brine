const { test, expect } = require('@playwright/test');

const baseURL = process.env.BRINE_FIXTURE_BASE_URL;
test.skip(!baseURL, 'Set BRINE_FIXTURE_BASE_URL to a read-only fixture');

// One of each foundation component, built from the shipped class names.
const sampler = `
<div id="ui-sampler">
  <button class="ui-button" id="s-button">Default</button>
  <button class="ui-button ui-button-primary" id="s-primary">Primary</button>
  <span class="ui-badge ui-badge-ok" id="s-badge-ok">Running</span>
  <span class="ui-badge ui-badge-err" id="s-badge-err">Failed</span>
  <span class="ui-badge ui-badge-unknown" id="s-badge-unknown">Unknown</span>
  <span class="ui-status ui-status-warn" id="s-status-warn">Warn</span>
  <span class="ui-statebar" id="s-statebar"><span class="ui-seg-ok" style="flex:3"></span><span class="ui-seg-err" style="flex:1"></span></span>
  <kbd class="ui-kbd" id="s-kbd">G</kbd>
  <table class="ui-table" id="s-table"><tbody><tr class="ui-row" aria-selected="true"><td id="s-cell">homepage</td></tr></tbody></table>
  <div class="ui-tabs" role="tablist"><button role="tab" aria-selected="true" id="s-tab">Compose</button></div>
  <div class="ui-banner" id="s-banner"><span class="ui-banner-title">Problem</span></div>
</div>`;

async function open(page, theme, route = '/settings') {
  await page.addInitScript(value => localStorage.setItem('theme', value), theme);
  const response = await page.goto(new URL(route, baseURL).href);
  expect(response.status()).toBe(200);
  await expect(page.locator('main')).toBeVisible();
  await expect(page.locator('html')).toHaveAttribute('data-theme', theme);
}

// Resolve a CSS value (usually a token) to the browser's computed colour.
const resolve = (page, property, value) => page.evaluate(([property, value]) => {
  const probe = document.createElement('span');
  probe.style.setProperty(property, value);
  document.body.appendChild(probe);
  const resolved = getComputedStyle(probe)[property === 'background' ? 'backgroundColor' : property];
  probe.remove();
  return resolved;
}, [property, value]);
const computed = (page, selector, property) => page.locator(selector).evaluate((el, property) => getComputedStyle(el)[property], property);

for (const theme of ['dark', 'light']) {
  for (const route of ['/', '/stacks']) {
    test(`foundation stylesheet and tokens apply on ${route} in ${theme}`, async ({ page }) => {
      await open(page, theme, route);

      // The bundle is linked after the theme tokens, and the old build is gone.
      const hrefs = await page.locator('link[rel="stylesheet"]').evaluateAll(links => links.map(link => new URL(link.href).pathname));
      expect(hrefs.indexOf('/static/vendor/brine.css')).toBeGreaterThan(hrefs.indexOf('/static/theme.css'));
      expect(hrefs).not.toContain('/static/vendor/app.css');
      const layers = await page.evaluate(() => [...document.styleSheets].flatMap(sheet => [...sheet.cssRules]).filter(rule => rule instanceof CSSLayerStatementRule).map(rule => rule.nameList.join(',')));
      expect(layers).toContain('base,components,pages');

      // Semantic tokens resolve for this theme and differ between themes where they should.
      const tokens = await page.evaluate(() => Object.fromEntries(['--surface-bg', '--surface-panel', '--text-default', '--accent', '--status-ok', '--status-err'].map(name => [name, getComputedStyle(document.documentElement).getPropertyValue(name).trim()])));
      for (const [name, value] of Object.entries(tokens)) expect(value, name).not.toBe('');
      expect(tokens['--surface-bg']).toBe(theme === 'dark' ? '#000000' : '#fafafa');
      // The legacy aliases are gone; only the semantic names resolve.
      const removed = await page.evaluate(() => ['--color-bg', '--color-text', '--status-success', '--layer-toast', '--backdrop'].map(name => getComputedStyle(document.documentElement).getPropertyValue(name).trim()));
      expect(removed).toEqual(['', '', '', '', '']);

      await page.locator('main').evaluate((main, html) => main.insertAdjacentHTML('beforeend', html), sampler);

      // Component tokens resolve to the semantic token values.
      expect(await computed(page, '#s-button', 'backgroundColor')).toBe(await resolve(page, 'background', 'var(--surface-panel)'));
      expect(await computed(page, '#s-button', 'color')).toBe(await resolve(page, 'color', 'var(--text-default)'));
      expect(await computed(page, '#s-primary', 'backgroundColor')).toBe(await resolve(page, 'background', 'var(--accent)'));
      expect(await computed(page, '#s-primary', 'color')).toBe(await resolve(page, 'color', 'var(--text-on-accent)'));
      expect(await computed(page, '#s-badge-ok', 'color')).toBe(await resolve(page, 'color', 'var(--status-ok)'));
      expect(await computed(page, '#s-badge-ok', 'backgroundColor')).toBe(await resolve(page, 'background', 'var(--status-ok-fill)'));
      expect(await computed(page, '#s-badge-err', 'borderTopColor')).toBe(await resolve(page, 'color', 'var(--status-err-line)'));
      expect(await computed(page, '#s-badge-unknown', 'borderTopStyle')).toBe('dashed');
      expect(await computed(page, '#s-status-warn', 'color')).toBe(await resolve(page, 'color', 'var(--status-warn)'));
      expect(await computed(page, '#s-statebar > .ui-seg-ok', 'backgroundColor')).toBe(await resolve(page, 'background', 'var(--status-ok)'));
      expect(await computed(page, '#s-kbd', 'borderBottomWidth')).toBe('2px');
      expect(await computed(page, '#s-cell', 'boxShadow')).toContain(await resolve(page, 'color', 'var(--accent)'));
      expect(await computed(page, '#s-tab', 'color')).toBe(await resolve(page, 'color', 'var(--text-default)'));
      expect(await computed(page, '#s-banner', 'borderTopColor')).not.toBe('rgba(0, 0, 0, 0)');

      // The `hidden` attribute still beats a component's display (base layer, !important).
      expect(await page.evaluate(() => {
        const button = document.createElement('button');
        button.className = 'ui-button';
        document.body.appendChild(button);
        const shown = getComputedStyle(button).display;
        button.hidden = true;
        const result = [shown, getComputedStyle(button).display];
        button.remove();
        return result;
      })).toEqual(['inline-flex', 'none']);
    });
  }
}

test('component transitions and animations are disabled for reduced motion', async ({ page }) => {
  await page.emulateMedia({ reducedMotion: 'reduce' });
  await open(page, 'dark');
  await page.locator('main').evaluate((main, html) => main.insertAdjacentHTML('beforeend', html + '<span class="ui-skeleton" id="s-skeleton"></span><span class="ui-spinner" id="s-spinner"></span>'), sampler);
  expect(await computed(page, '#s-skeleton', 'animationName')).toBe('none');
  expect(await computed(page, '#s-spinner', 'animationName')).toBe('none');
});

test('stylesheet and mobile table cards follow the layout contract at 390px', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await open(page, 'light');
  await page.locator('main').evaluate(main => main.insertAdjacentHTML('beforeend', `
    <table class="ui-table ui-table-cards" id="s-cards"><thead><tr><th>Name</th></tr></thead>
    <tbody><tr class="ui-row" aria-selected="true"><td class="ui-cell-name" data-l="">homepage</td><td data-l="Updated" id="s-label">2 min ago</td></tr></tbody></table>`));
  expect(await computed(page, '#s-cards thead', 'display')).toBe('none');
  expect(await computed(page, '#s-cards tbody tr', 'display')).toBe('flex');
  expect(await page.locator('#s-label').evaluate(el => getComputedStyle(el, '::before').content)).toContain('Updated');
});
