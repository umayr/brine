const { test, expect } = require('@playwright/test');

const baseURL = process.env.BRINE_FIXTURE_BASE_URL;
test.skip(!baseURL, 'Set BRINE_FIXTURE_BASE_URL to a read-only fixture');

// A theme is tier 1 only: the neutral ramp, the accent hue and the status hues. Nothing below
// overrides a semantic token, a component or a page rule, so this proves a theme can be swapped
// by editing static/theme.css tier 1 alone. Hex values are converted for computed-style asserts.
const rgb = hex => `rgb(${[1, 3, 5].map(i => parseInt(hex.slice(i, i + 2), 16)).join(', ')})`;
const themes = {
  dark: {
    '--n-0': '#06101c', '--n-1': '#0d1b2c', '--n-2': '#122338', '--n-3': '#182c47', '--n-4': '#1f3856', '--n-5': '#294768',
    '--n-6': '#3f6491', '--n-7': '#8aa1bd', '--n-8': '#aabdd4', '--n-9': '#e8f0fa', '--n-10': '#ffffff', '--n-on-accent': '#1a0a00',
    '--accent-sage': '#ff8a1f', '--hue-ok': '#2fd4a8', '--hue-err': '#ff6b8b',
  },
  light: {
    '--n-0': '#f4f0e6', '--n-1': '#fffaf0', '--n-2': '#fffaf0', '--n-3': '#ebe4d2', '--n-4': '#ddd4be', '--n-5': '#c9bea3',
    '--n-6': '#a89a79', '--n-7': '#6b5f44', '--n-8': '#574c33', '--n-9': '#2a2316', '--n-10': '#000000', '--n-on-accent': '#fffdf8',
    '--accent-sage': '#0f5f8a', '--hue-ok': '#0b6b57', '--hue-err': '#a3123a',
  },
};
// The same specificity as theme.css's `:root[data-theme]` blocks, injected after them.
const sheet = Object.entries(themes).map(([mode, values]) =>
  `:root[data-theme="${mode}"] { ${Object.entries(values).map(([k, v]) => `${k}: ${v};`).join(' ')} }`).join('\n');

for (const mode of ['dark', 'light']) {
  test(`overriding only tier-1 primitives re-themes the shell and components in ${mode} mode`, async ({ page }) => {
    const t = themes[mode];
    await page.addInitScript(value => localStorage.setItem('theme', value), mode);
    await page.goto(new URL('/stacks', baseURL).href);
    await expect(page.locator('html')).toHaveAttribute('data-theme', mode);
    const stock = await page.evaluate(() => ({
      accent: getComputedStyle(document.querySelector('.ui-shell-nav a[aria-current="page"]')).borderBottomColor,
      shell: getComputedStyle(document.querySelector('.ui-shell')).backgroundColor,
    }));
    await page.addStyleTag({ content: sheet });
    await page.evaluate(() => {
      const probe = document.createElement('div');
      probe.id = 'theme-probe';
      probe.innerHTML = '<a href="#theme-probe" id="probe-link">Probe link</a><button type="button" class="ui-button ui-button-primary" id="probe-primary">Primary</button>'
        + '<button type="button" class="ui-button" id="probe-secondary">Secondary</button><span class="ui-mark ui-mark-ok" id="probe-ok"></span>'
        + '<span class="ui-word ui-word-wrong" id="probe-err">Err</span><span class="ui-statebar" id="probe-bar"><span class="ui-seg-ok" style="flex:1"></span></span>';
      document.body.prepend(probe);
    });

    // The override replaced the stock theme.
    expect(stock.accent).not.toBe(rgb(t['--accent-sage']));
    await expect(page.locator('html')).toHaveCSS('background-color', rgb(t['--n-0']));
    // Shell: surface, line, link states and the accent underline on the current page.
    const shell = page.locator('.ui-shell');
    await expect(shell).toHaveCSS('background-color', rgb(t['--n-1']));
    await expect(shell).toHaveCSS('border-bottom-color', rgb(t['--n-5']));
    await expect(page.locator('.ui-shell-nav a[aria-current="page"]')).toHaveCSS('border-bottom-color', rgb(t['--accent-sage']));
    await expect(page.locator('.ui-shell-nav a[aria-current="page"]')).toHaveCSS('color', rgb(t['--n-9']));
    await expect(page.locator('.ui-shell-nav a:not([aria-current])').first()).toHaveCSS('color', rgb(t['--n-8']));
    // Buttons.
    const primary = page.locator('#probe-primary');
    await expect(primary).toHaveCSS('background-color', rgb(t['--accent-sage']));
    await expect(primary).toHaveCSS('color', rgb(t['--n-on-accent']));
    const secondary = page.locator('#probe-secondary');
    await expect(secondary).toHaveCSS('background-color', rgb(t['--n-1']));
    await expect(secondary).toHaveCSS('color', rgb(t['--n-9']));
    // Marks and words follow the status hues, and the state bar segment does too.
    expect(await page.locator('#probe-ok').evaluate(el => getComputedStyle(el, '::before').backgroundColor)).toBe(rgb(t['--hue-ok']));
    await expect(page.locator('#probe-err')).toHaveCSS('color', rgb(t['--hue-err']));
    await expect(page.locator('#probe-bar .ui-seg-ok')).toHaveCSS('background-color', rgb(t['--hue-ok']));
    // Focus ring: reached with the keyboard, drawn in the new accent.
    await page.keyboard.press('Tab');
    await expect(page.locator('#probe-link')).toBeFocused();
    await expect(page.locator('#probe-link')).toHaveCSS('outline-color', rgb(t['--accent-sage']));
    await expect(page.locator('#probe-link')).toHaveCSS('outline-style', 'solid');
    await page.keyboard.press('Tab');
    await expect(primary).toBeFocused();
    await expect(primary).toHaveCSS('outline-color', rgb(t['--accent-sage']));
  });
}
