const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const { stackPath } = require('./helpers/stack.cjs');

const root = path.resolve(__dirname, '..');
const read = file => fs.readFileSync(path.join(root, file), 'utf8');
function files(dir, extensions) {
  return fs.readdirSync(path.join(root, dir), { withFileTypes: true }).flatMap(entry => {
    const name = path.posix.join(dir, entry.name);
    if (entry.isDirectory()) return files(name, extensions);
    return extensions.some(ext => name.endsWith(ext)) && !name.endsWith('_test.go') ? [name] : [];
  });
}

const cssFiles = () => files('internal/web/assets/css', ['.css']).filter(file => !path.basename(file).startsWith('.'));
// Every authored CSS file is held to the same rules: no legacy exclusions.
const ownedCssFiles = cssFiles;
const stripComments = css => css.replace(/\/\*[\s\S]*?\*\//g, '');

// Match complete class tokens, not tag names, identifiers, IDs, or select-none.
const oldClass = /^(?:btn(?:-(?:primary|ghost|outline|error|success|warning|sm|xs))?|badge(?:-(?:success|warning|error|info|primary|ghost|outline|sm|xs))?|alert(?:-(?:error|success|warning|info|sm))?|input(?:-(?:sm|xs|bordered))?|textarea(?:-bordered)?|select(?:-(?:sm|xs|bordered))?|checkbox(?:-(?:sm|error|warning|primary))?|toggle(?:-(?:xs|success))?|loading(?:-(?:sm|xs|spinner))?|table(?:-sm)?|form-control|label(?:-text(?:-alt)?)?|modal(?:-(?:box|action|backdrop))?|toast(?:-(?:top|end))?|divider|rounded-box|(?:bg|border(?:-b)?|divide)-base-(?:100|200|300)(?:\/\d+)?|text-base-content(?:\/\d+)?|(?:text|bg|border)-primary(?:\/\d+)?)$/;
function checkTokens(file, value) {
  for (const token of value.split(/\s+/)) {
    const unmodified = token.split(':').pop();
    assert.ok(!oldClass.test(unmodified), `${file}: obsolete class ${token}`);
    assert.doesNotMatch(unmodified, /^text-foreground\/\d+$/, `${file}: use contrast-tested muted/dim tokens, not low-opacity text`);
  }
}

test('production dependencies do not load DaisyUI, Tailwind or PostCSS', () => {
  const pkg = JSON.parse(read('package.json'));
  assert.ok(!('daisyui' in { ...pkg.dependencies, ...pkg.devDependencies, ...pkg.optionalDependencies }));
  const lock = JSON.parse(read('package-lock.json'));
  assert.ok(!Object.keys(lock.packages || {}).some(key => /(?:^|\/)daisyui$/.test(key)));
  const deps = Object.keys({ ...pkg.dependencies, ...pkg.devDependencies, ...pkg.optionalDependencies });
  for (const name of ['tailwindcss', 'postcss', 'autoprefixer']) assert.ok(!deps.includes(name), `${name} must not be a dependency`);
  assert.ok(!Object.keys(lock.packages || {}).some(key => /(?:^|\/)(?:tailwindcss|postcss|autoprefixer)$/.test(key)), 'lockfile still resolves Tailwind or PostCSS');
});

test('production class-bearing strings do not use DaisyUI component or color classes', () => {
  const sources = [
    ...files('internal/web/templates', ['.html']),
    ...files('internal/web', ['.go']),
    'internal/web/static/ui.js', 'internal/web/assets/editor.js', 'internal/auth/auth.go', 'internal/auth/factor_pages.go',
  ];
  for (const file of sources) {
    const source = read(file);
    // HTML/Go fragment class attributes, including JS HTML template literals.
    for (const match of source.matchAll(/\bclass\s*=\s*["']([^"']*)["']/g)) checkTokens(file, match[1]);
    // Dynamic class assignments and classList operations, not arbitrary JS strings.
    for (const match of source.matchAll(/(?:\.className\s*=|\.classList\.(?:add|remove|toggle|replace)\s*\()\s*(["'`])([\s\S]*?)\1/g)) checkTokens(file, match[2]);
  }
});

test('source styles use Brine tokens and not DaisyUI selectors or theme variables', () => {
  for (const file of ownedCssFiles()) {
    const css = stripComments(read(file));
    assert.doesNotMatch(css, /--(?:b1|b2|b3|bc|p|pc|su|wa|er|in)\b/, file);
    for (const match of css.matchAll(/\.([a-z][a-z0-9-]*)(?=[\s:{.#>+~,\[])/g)) {
      assert.ok(!oldClass.test(match[1]), `${file}: obsolete CSS selector .${match[1]}`);
    }
  }
  const theme = read('internal/web/static/theme.css');
  for (const token of ['surface-bg', 'surface-panel', 'surface-raised', 'line-default', 'text-default', 'text-muted', 'text-dim', 'accent', 'text-on-accent', 'status-ok', 'status-warn', 'status-err', 'status-info', 'font-family', 'radius-control', 'control-height']) {
    assert.match(theme, new RegExp(`--${token}\\s*:`), `missing --${token}`);
  }
  const layout = read('internal/web/templates/layout.html');
  assert.ok(layout.indexOf('static "theme.css"') >= 0 && layout.indexOf('static "theme.css"') < layout.indexOf('static "vendor/brine.css"'));
});

// Exercise preference behavior without a browser, server or third-party DOM.
function themeHarness(initial = {}, { dark = false, failReads = false, failWrites = false, links = [] } = {}) {
  const values = new Map(Object.entries(initial));
  const listeners = {};
  const docListeners = {};
  const controls = {
    'preference-storage-warning': {}, 'preference-feedback': {},
  };
  const radios = ['sage', 'glacier', 'lilac', 'sand', 'rose', 'graphite'].map(value => ({ value }));
  const prefs = [['theme', 'system'], ['theme', 'light'], ['theme', 'dark'], ['density', 'comfortable'], ['density', 'compact']].map(([property, value]) => {
    const button = { dataset: { pref: `${property}:${value}` }, pressed: 'false', setAttribute(name, next) { if (name === 'aria-pressed') button.pressed = next; } };
    return button;
  });
  const pressed = property => prefs.filter(b => b.pressed === 'true' && b.dataset.pref.startsWith(property + ':')).map(b => b.dataset.pref.split(':')[1]);
  const switches = [{}];
  const found = { '[data-pref]': prefs, 'input[name="brine-accent"]': radios, '[data-theme-toggle]': switches,
    'link[rel="icon"], link[rel="apple-touch-icon"], link[rel="manifest"]': links };
  const root = { dataset: {}, style: {} };
  const storage = {
    getItem(key) { if (failReads) throw new Error('storage disabled'); return values.get(key) ?? null; },
    setItem(key, value) { if (failWrites) throw new Error('storage full'); values.set(key, value); },
    removeItem(key) { if (failWrites) throw new Error('storage disabled'); values.delete(key); },
  };
  let mediaChanged;
  const media = { matches: dark, addEventListener(type, callback) { mediaChanged = callback; } };
  const events = [];
  const window = {
    matchMedia: () => media,
    addEventListener(type, callback) { listeners[type] = callback; },
    dispatchEvent(event) { events.push(event); },
  };
  const document = {
    documentElement: root,
    getElementById: id => controls[id] || null,
    querySelector: () => null, // no theme-color tag
    querySelectorAll: selector => found[selector] || [],
    addEventListener(type, callback) { docListeners[type] = callback; },
  };
  vm.runInNewContext(read('internal/web/static/theme.js'), {
    window, document, localStorage: storage,
    CustomEvent: class { constructor(type, options) { this.type = type; this.detail = options.detail; } },
  });
  return { window, root, controls, radios, switches, prefs, pressed, values, storage, listeners, docListeners, events, media,
    systemChange(value) { media.matches = value; mediaChanged(); } };
}

test('appearance migrates legacy themes and validates stored preferences', () => {
  assert.equal(themeHarness({ theme: 'night' }).root.dataset.theme, 'dark');
  assert.equal(themeHarness({ theme: 'corporate' }).root.dataset.theme, 'light');
  const h = themeHarness({ theme: 'invalid', 'brine-accent': 'invalid', 'brine-density': 'invalid' }, { dark: true });
  assert.deepEqual(h.root.dataset, { theme: 'dark', accent: 'sage', density: 'comfortable' });
  assert.deepEqual(h.pressed('theme'), ['system']);
  h.systemChange(false);
  assert.equal(h.root.dataset.theme, 'light');
  h.window.setBrineTheme('dark');
  h.systemChange(false);
  assert.equal(h.root.dataset.theme, 'dark');
  h.window.setBrineAccent('not-a-color');
  h.window.setBrineDensity('not-a-density');
  h.window.setBrineTheme('not-a-theme');
  assert.deepEqual(h.root.dataset, { theme: 'dark', accent: 'sage', density: 'comfortable' });
});

test('appearance updates controls, persists selections and resets only owned keys', () => {
  const h = themeHarness({ draft: 'unsaved source' });
  const choose = pref => h.docListeners.click({ target: { closest: selector => (selector === 'button[data-pref]' ? h.prefs.find(b => b.dataset.pref === pref) : null) } });
  choose('theme:light');
  choose('density:compact');
  assert.deepEqual([h.pressed('theme'), h.pressed('density')], [['light'], ['compact']]);
  const change = (selector, target) => h.docListeners.change({ target: { ...target, matches: s => s === selector } });
  change('input[name="brine-accent"]', { value: 'rose' });
  assert.deepEqual(h.root.dataset, { theme: 'light', accent: 'rose', density: 'compact' });
  assert.equal(h.values.get('brine-accent'), 'rose');
  assert.equal(h.values.get('brine-density'), 'compact');
  assert.equal(h.values.get('theme'), 'light');
  assert.deepEqual(h.radios.filter(r => r.checked).map(r => r.value), ['rose']);
  assert.equal(h.events.at(-1).type, 'brine:theme');
  assert.equal(h.events.at(-1).detail.density, 'compact');
  for (const [checked, theme] of [[true, 'dark'], [false, 'light']]) {
    assert.equal(h.switches[0].checked, !checked);
    change('[data-theme-toggle]', { checked });
    assert.deepEqual([h.root.dataset.theme, h.values.get('theme'), h.switches[0].checked], [theme, theme, checked]);
  }
  h.docListeners.click({ target: { closest: selector => (selector === '[data-reset-appearance]' ? {} : null) } });
  assert.deepEqual([...h.values], [['draft', 'unsaved source']]);
  assert.deepEqual(h.root.dataset, { theme: 'light', accent: 'sage', density: 'comfortable' });
  assert.match(h.controls['preference-feedback'].textContent, /reset/);
});

test('the icons of the page follow the accent', () => {
  const sage = ['/static/phone/sage-192.png?v=a1', '/static/phone/sage-touch.png?v=b2', '/static/phone/app.webmanifest'];
  const links = sage.map(href => ({ dataset: {}, href, getAttribute() { return this.href; }, setAttribute(_, value) { this.href = value; } }));
  const h = themeHarness({ 'brine-accent': 'rose' }, { links });
  const shown = () => links.map(link => link.href);
  assert.deepEqual(shown(), ['/static/phone/rose-192.png', '/static/phone/rose-touch.png', '/static/phone/rose.webmanifest']);
  h.window.setBrineAccent('lilac');
  assert.deepEqual(shown(), ['/static/phone/lilac-192.png', '/static/phone/lilac-touch.png', '/static/phone/lilac.webmanifest']);
  h.window.resetBrinePreferences();
  assert.deepEqual(shown(), sage);
});

test('appearance synchronizes local storage and system changes but ignores session storage', () => {
  const h = themeHarness();
  h.values.set('theme', 'dark');
  h.values.set('brine-accent', 'lilac');
  h.listeners.storage({ key: 'theme', storageArea: {} });
  assert.equal(h.root.dataset.accent, 'sage');
  h.listeners.storage({ key: 'unrelated', storageArea: h.storage });
  assert.equal(h.root.dataset.accent, 'sage');
  h.listeners.storage({ key: 'theme', storageArea: h.storage });
  assert.deepEqual(h.root.dataset, { theme: 'dark', accent: 'lilac', density: 'comfortable' });
  h.values.clear();
  h.listeners.storage({ key: null, storageArea: h.storage });
  h.systemChange(true);
  assert.deepEqual(h.root.dataset, { theme: 'dark', accent: 'sage', density: 'comfortable' });
  assert.deepEqual(h.pressed('theme'), ['system']);
});

test('appearance still works in memory when storage reads or writes fail', () => {
  for (const options of [{ failReads: true }, { failWrites: true }]) {
    const h = themeHarness({}, options);
    h.window.setBrineTheme('dark');
    h.window.setBrineAccent('glacier');
    h.window.setBrineDensity('compact');
    h.docListeners.DOMContentLoaded();
    assert.deepEqual(h.root.dataset, { theme: 'dark', accent: 'glacier', density: 'compact' });
    assert.equal(h.controls['preference-storage-warning'].hidden, false);
    assert.match(h.controls['preference-feedback'].textContent, /this tab only/);
    h.window.resetBrinePreferences();
    assert.deepEqual(h.root.dataset, { theme: 'light', accent: 'sage', density: 'comfortable' });
  }
});

test('stream status handles markers split at every chunk boundary', () => {
  const { createStreamStatus } = require('../internal/web/static/ui.js');
  for (const marker of ['[brine:error]', '[brine:done]']) {
    for (let split = 1; split < marker.length; split++) {
      const stream = createStreamStatus();
      stream.push('normal output\n' + marker.slice(0, split));
      assert.equal(stream.status.error, false);
      assert.equal(stream.status.done, false);
      stream.push(marker.slice(split) + '\n');
      assert.equal(stream.status.error, marker === '[brine:error]');
      assert.equal(stream.status.done, marker === '[brine:done]');
    }
  }
});

test('what a Git remote says is no end of a push', () => {
  const { createStreamStatus } = require('../internal/web/static/ui.js');
  const stream = createStreamStatus();
  stream.push('remote: [brine:done] git push complete\nremote: \r[brine:error] no\n');
  assert.deepEqual(stream.status, { error: false, done: false });
});

// The push of the stack page (stack-push.js), run against the elements of context.
async function pushStack(context) {
  const source = read('internal/web/static/stack-push.js');
  Object.assign(context, {name: 'test', at: 'local/test', byId: context.document.getElementById, holdStackActions: () => () => {}, Event});
  context.document.dispatchEvent = () => {}; // an open plan closes
  vm.createContext(context);
  vm.runInContext(source.slice(source.indexOf('function setActionStatus('), source.lastIndexOf('})();')), context);
  await context.pushStack('{}');
}

test('streamed Git push reports interrupted streams as unknown, and the stack index deploys nothing itself', async () => {
  const ui = require('../internal/web/static/ui.js');
  for (const scenario of ['eof', 'read-error', 'fetch-error', 'error-marker', 'done-marker']) {
    const expected = scenario === 'error-marker' ? 'failed' : scenario === 'done-marker' ? 'complete' : 'unknown';
    const fetch = async () => {
      if (scenario === 'fetch-error') throw new Error('network');
      let count = 0;
      return {ok: true, body: {getReader: () => ({read: async () => {
        if (count++ === 0) return {done: false, value: new TextEncoder().encode(scenario === 'error-marker' ? '[brine:error] failure\n' : scenario === 'done-marker' ? '[brine:done] complete\n' : 'partial output\n')};
        if (scenario === 'read-error') throw new Error('disconnected');
        return {done: true};
      }})}};
    };
    const elements = Object.fromEntries(['action-output', 'action-log', 'action-title', 'action-status', 'host-plan-button', 'plan-result'].map(id => [id, {textContent: '', dataset: {}, classList: {remove() {}}, replaceChildren() {}}]));
    const context = {document: {body: {dataset: {}}, getElementById: id => elements[id] || null, querySelectorAll: () => []}, htmx: {trigger() {}}, fetch, BrineUI: ui, brineHeaders: x => x, showToast() {}, TextDecoder, Date};
    elements['action-status'].firstElementChild = {}; elements['action-status'].lastElementChild = {};
    await pushStack(context);
    assert.equal(elements['action-status'].lastElementChild.textContent, expected, `detail ${scenario}`);
    assert.equal(elements['action-status'].firstElementChild.className, 'ui-mark ui-mark-' + (expected === 'complete' ? 'ok' : expected === 'failed' ? 'wrong' : 'unknown'), `detail ${scenario}`);
    if (expected === 'unknown') assert.match(elements['action-log'].textContent, /Inspect the local repository and remote branch before retrying/);
  }
  // The stack list deploys nothing itself: every stack is reviewed on its page.
  assert.ok(!read('internal/web/templates/stacks/index.html').includes('deployStack'));
});

test('new file fields assign untrusted names as DOM values, never HTML', () => {
  const { createFileFields } = require('../internal/web/static/ui.js');
  const doc = { createElement: () => ({ style: {}, setAttribute(name, value) { this[name] = value; } }) };
  const name = '\"><img src=x onerror=alert(1)>.pkl';
  const fields = createFileFields(doc, name);
  assert.equal(fields.input.value, name);
  assert.equal(fields.textarea['aria-label'], 'Contents of ' + name);
  assert.equal(fields.textarea.placeholder, '// ' + name);
  assert.equal(fields.input.innerHTML, undefined);
  assert.equal(fields.textarea.innerHTML, undefined);
});

test('built CSS retains every authored component variant for dynamic Go/HTMX fragments', () => {
  const built = read('internal/web/static/vendor/brine.css');
  const sources = ownedCssFiles().map(read);
  for (const selector of new Set(sources.flatMap(source => source.match(/\.ui-[a-z][a-z0-9-]*/g) || []))) {
    assert.ok(built.includes(selector), `missing ${selector}: rebuild assets and keep the full owned component API`);
  }
  assert.ok(built.startsWith('@layer base,components,pages;'), 'layer order must be declared first');
});

// ---- UI foundation: CSS pipeline, tokens and component classes ----------------

const declared = css => new Set([...stripComments(css).matchAll(/(--[a-z0-9-]+)\s*:/g)].map(match => match[1]));
const NAMED_COLORS = ['aliceblue', 'antiquewhite', 'aqua', 'aquamarine', 'azure', 'beige', 'bisque', 'black', 'blanchedalmond', 'blue', 'blueviolet', 'brown', 'burlywood', 'cadetblue', 'chartreuse', 'chocolate', 'coral', 'cornflowerblue', 'cornsilk', 'crimson', 'cyan', 'darkblue', 'darkcyan', 'darkgoldenrod', 'darkgray', 'darkgreen', 'darkgrey', 'darkkhaki', 'darkmagenta', 'darkolivegreen', 'darkorange', 'darkorchid', 'darkred', 'darksalmon', 'darkseagreen', 'darkslateblue', 'darkslategray', 'darkslategrey', 'darkturquoise', 'darkviolet', 'deeppink', 'deepskyblue', 'dimgray', 'dimgrey', 'dodgerblue', 'firebrick', 'floralwhite', 'forestgreen', 'fuchsia', 'gainsboro', 'ghostwhite', 'gold', 'goldenrod', 'gray', 'green', 'greenyellow', 'grey', 'honeydew', 'hotpink', 'indianred', 'indigo', 'ivory', 'khaki', 'lavender', 'lavenderblush', 'lawngreen', 'lemonchiffon', 'lightblue', 'lightcoral', 'lightcyan', 'lightgoldenrodyellow', 'lightgray', 'lightgreen', 'lightgrey', 'lightpink', 'lightsalmon', 'lightseagreen', 'lightskyblue', 'lightslategray', 'lightslategrey', 'lightsteelblue', 'lightyellow', 'lime', 'limegreen', 'linen', 'magenta', 'maroon', 'mediumaquamarine', 'mediumblue', 'mediumorchid', 'mediumpurple', 'mediumseagreen', 'mediumslateblue', 'mediumspringgreen', 'mediumturquoise', 'mediumvioletred', 'midnightblue', 'mintcream', 'mistyrose', 'moccasin', 'navajowhite', 'navy', 'oldlace', 'olive', 'olivedrab', 'orange', 'orangered', 'orchid', 'palegoldenrod', 'palegreen', 'paleturquoise', 'palevioletred', 'papayawhip', 'peachpuff', 'peru', 'pink', 'plum', 'powderblue', 'purple', 'rebeccapurple', 'red', 'rosybrown', 'royalblue', 'saddlebrown', 'salmon', 'sandybrown', 'seagreen', 'seashell', 'sienna', 'silver', 'skyblue', 'slateblue', 'slategray', 'slategrey', 'snow', 'springgreen', 'steelblue', 'tan', 'teal', 'thistle', 'tomato', 'turquoise', 'violet', 'wheat', 'white', 'whitesmoke', 'yellow', 'yellowgreen'];

test('component CSS contains no raw colour literals; colours come from theme tokens', () => {
  const files = ownedCssFiles();
  assert.ok(files.length >= 20, 'expected the component files');
  for (const file of files) {
    // Drop comments, strings (url paths), custom property names and var() fallbacks' names, then selectors.
    const css = stripComments(read(file)).replace(/"[^"]*"|'[^']*'/g, '""').replace(/--[a-z0-9-]+/g, '--x');
    const values = [...css.matchAll(/(?:^|[;{\s])[a-z-]+\s*:\s*([^;{}]+)(?=[;}])/g)].map(match => match[1]);
    for (const value of values) {
      assert.doesNotMatch(value, /#[0-9a-fA-F]{3,8}\b/, `${file}: hex colour in "${value}"`);
      assert.doesNotMatch(value, /\b(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch|color)\(/, `${file}: colour function in "${value}"`);
      for (const word of value.split(/[^a-zA-Z]+/)) {
        assert.ok(!NAMED_COLORS.includes(word.toLowerCase()), `${file}: named colour "${word}" in "${value}"`);
      }
    }
  }
});

test('the three levels that ask to be looked at have three marks and three tones', () => {
  const marks = stripComments(read('internal/web/assets/css/components/mark.css'));
  const alerts = stripComments(read('internal/web/assets/css/components/alert.css'));
  const theme = read('internal/web/static/theme.css');
  const levels = ['wrong', 'waiting', 'info'].map(level => {
    const symbol = marks.match(new RegExp(`\\.ui-mark-${level}::before \\{[^}]*?[; ]mask: var\\((--symbol-[a-z]+)\\)`))[1];
    const mark = marks.match(new RegExp(`--mark-${level}: var\\((--status-[a-z]+)\\)`))[1];
    const alert = alerts.match(new RegExp(`\\.ui-alert-${level} \\{[^}]*--alert-tone: var\\((--status-[a-z]+)\\)`))[1];
    assert.equal(alert, mark, `${level}: the mark and the notice have one tone`);
    const icon = theme.match(new RegExp(`${symbol}: url\\("/static/([^"]+)"\\)`))[1];
    return { shape: read(`internal/web/static/${icon}`), tone: theme.match(new RegExp(`${mark}: var\\((--hue-[a-z]+)\\)`))[1] };
  });
  assert.equal(new Set(levels.map(level => level.shape)).size, 3, 'three shapes');
  assert.deepEqual(levels.map(level => level.tone), ['--hue-err', '--hue-warn', '--hue-info']);
});

test('theme.css is tiered: both themes define the primitives; semantic tokens use only primitives', () => {
  const theme = read('internal/web/static/theme.css');
  const tier1 = theme.slice(theme.indexOf('TIER 1: PRIMITIVES'), theme.indexOf('TIER 2: SEMANTIC'));
  const tier2 = theme.slice(theme.indexOf('TIER 2: SEMANTIC'));
  assert.ok(tier1 && tier2, 'theme.css must keep its tier markers');
  assert.ok(!/LEGACY ALIASES \(remove/.test(theme), 'legacy alias block must stay removed');
  const block = (selector) => {
    const start = tier1.indexOf(selector);
    assert.ok(start >= 0, `missing ${selector}`);
    return tier1.slice(start, tier1.indexOf('\n}', start));
  };
  const dark = declared(block(':root[data-theme="dark"] {'));
  const light = declared(block(':root[data-theme="light"] {'));
  for (const token of ['--n-0', '--n-1', '--n-9', '--n-on-accent', '--hue-ok', '--hue-warn', '--hue-err', '--hue-info', '--accent-sage', '--accent-graphite', '--syntax-keyword', '--pal-scrim']) {
    assert.ok(dark.has(token), `dark theme missing ${token}`);
    assert.ok(light.has(token), `light theme missing ${token}`);
  }
  for (const token of light) {
    if (token === '--pal-shadow' || token === '--pal-shadow-strong' || token === '--pal-shadow-none') continue;
    assert.ok(dark.has(token), `dark theme missing ${token} defined by light`);
  }
  const semantic = declared(tier2);
  for (const token of ['--surface-bg', '--surface-panel', '--surface-raised', '--surface-overlay', '--text-default', '--text-muted', '--text-dim', '--text-on-accent', '--line-default', '--accent', '--focus-ring',
    ...['ok', 'warn', 'err', 'info', 'unknown', 'neutral'].flatMap(tone => [`--status-${tone}`, `--status-${tone}-fill`, `--status-${tone}-line`]),
    '--space-4', '--font-size-sm', '--font-weight-medium', '--radius-control', '--control-height', '--motion-fast', '--ease-standard', '--z-dialog', '--shadow-dialog']) {
    assert.ok(semantic.has(token), `missing semantic token ${token}`);
  }
  const primitives = declared(tier1);
  for (const ref of stripComments(tier2).matchAll(/var\((--[a-z0-9-]+)/g)) {
    assert.ok(primitives.has(ref[1]) || semantic.has(ref[1]), `semantic tier references ${ref[1]}, which is neither a primitive nor a semantic token`);
  }
  // Raw colours live only in tier 1.
  assert.doesNotMatch(stripComments(tier2), /#[0-9a-fA-F]{3,8}\b|\brgba?\(/);
});

test('every custom property used by component CSS is declared in theme.css or the component', () => {
  const known = declared(read('internal/web/static/theme.css'));
  for (const file of ownedCssFiles()) for (const token of declared(read(file))) known.add(token);
  for (const file of ownedCssFiles()) {
    for (const ref of stripComments(read(file)).matchAll(/var\((--[a-z0-9-]+)/g)) {
      if (ref[1].startsWith('--tw-')) continue;
      assert.ok(known.has(ref[1]), `${file}: ${ref[1]} is not defined`);
    }
  }
});

test('every ui-* class used by templates, Go and JS is defined in the stylesheets', () => {
  const definedIn = ownedCssFiles().map(read).join('\n');
  const defined = new Set(definedIn.match(/\.ui-[a-z][a-z0-9-]*/g).map(selector => selector.slice(1)));
  const sources = [
    ...files('internal/web/templates', ['.html']),
    ...files('internal/web', ['.go']).filter(file => !file.includes('/assets/')),
    ...files('internal/web/static', ['.js']).filter(file => !file.includes('/vendor/')),
    'internal/auth/auth.go',
  ];
  for (const file of sources) {
    for (const match of read(file).matchAll(/(?<![\w/.-])(ui-[a-z][a-z0-9-]*)/g)) {
      const name = match[1];
      if (name.endsWith('-')) continue; // interpolated variant prefix, e.g. ui-notice-${type}
      assert.ok(defined.has(name), `${file}: class ${name} is not defined in any stylesheet`);
    }
  }
});

test('layout loads theme tokens before the bundled stylesheet', () => {
  const layout = read('internal/web/templates/layout.html');
  assert.ok(layout.indexOf('static "theme.css"') >= 0 && layout.indexOf('static "theme.css"') < layout.indexOf('static "vendor/brine.css"'));
  assert.doesNotMatch(layout, /vendor\/app\.css/);
});

test('git actions refresh revision state and streamed push failure remains failed', async () => {
  assert.match(read('internal/web/static/stack-page.js'), /closest\('\[data-git-refresh\]'\)\) htmx\.trigger\(document\.body, 'git-refresh'\)/);
  assert.match(read('internal/web/templates/stacks/detail.html'), /id="git-state-values"/);
  assert.match(read('internal/web/static/stack-workspace.js'), /addEventListener\('git-refresh'/);
  for (const [marker, expected] of [['[brine:error] push failed', 'failed'], ['[brine:done] git push complete', 'complete']]) {
    const elements = Object.fromEntries(['action-output', 'action-log', 'action-title', 'action-status', 'host-plan-button', 'plan-result'].map(id => [id, {textContent: '', dataset: {}, classList: {remove() {}}, replaceChildren(){}, scrollTop: 0, scrollHeight: 0}]));
    const events = []; let readCount = 0;
    elements['action-status'].firstElementChild = {}; elements['action-status'].lastElementChild = {};
    const context = {
      document: {body: {dataset: {}}, getElementById: id => elements[id] || null, querySelectorAll: () => []},
      htmx: {trigger: (_, name) => events.push(name)},
      fetch: async () => ({ok: true, body: {getReader: () => ({read: async () => readCount++ ? {done: true} : {done: false, value: new TextEncoder().encode(marker)}})}}),
      BrineUI: require('../internal/web/static/ui.js'), brineHeaders: headers => headers,
      showToast() {}, TextDecoder, Date,
    };
    await pushStack(context);
    assert.equal(elements['action-status'].lastElementChild.textContent, expected);
    assert.equal(elements['action-status'].lastElementChild.className, 'ui-word ui-word-' + (expected === 'complete' ? 'ok' : 'wrong'));
    assert.ok(events.includes('git-refresh'));
  }
});

test('the Live Updates preference is read in one place, and what is not one of its values is its default', () => {
  const { live } = require('../internal/web/static/ui.js');
  for (const [saved, want] of [
    [null, { enabled: true, interval: 5 }], ['{', { enabled: true, interval: 5 }],
    ['{"enabled":false,"interval":30}', { enabled: false, interval: 30 }], ['{"enabled":"no","interval":7}', { enabled: true, interval: 5 }],
  ]) {
    globalThis.localStorage = { getItem: () => saved };
    assert.deepEqual(live.read(), want);
  }
  delete globalThis.localStorage;
  assert.deepEqual(live.read(), { enabled: true, interval: 5 });
  for (const file of sourceFiles().filter(f => /^internal\/web\/(static|templates|assets)\/.*\.(js|html)$/.test(f) && !f.endsWith('static/ui.js'))) {
    assert.ok(!read(file).includes('brine-live-updates'), `${file}: read the preference with BrineUI.live`);
  }
});

test('log filtering is case-insensitive and can restore previously hidden lines', () => {
  const { filterLogLines } = require('../internal/web/static/ui.js');
  const lines = [{ textContent: 'Server ERROR' }, { textContent: 'server ready' }];
  const container = { children: lines };
  filterLogLines(container, 'error');
  assert.deepEqual(lines.map(line => line.hidden), [false, true]);
  const incoming = { textContent: 'another ERROR' };
  filterLogLines({ children: [incoming] }, 'error');
  assert.equal(incoming.hidden, false);
  const nonmatching = { textContent: 'all clear' };
  filterLogLines({ children: [nonmatching] }, 'error');
  assert.equal(nonmatching.hidden, true);
  filterLogLines(container, '');
  assert.deepEqual(lines.map(line => line.hidden), [false, false]);
});

test('container log EventSource closes when it ends and goes on after it was lost', () => {
  const source = read('internal/web/static/log-viewer.js');
  function harness(shown) {
    const elements = {
      'container-logs': { dataset: { logUrl: '/web/containers/x/logs' }, querySelector: () => ({ addEventListener() {} }), hasAttribute: () => false },
      'log-container': { childElementCount: 0, replaceChildren() {}, classList: { toggle() {} } },
      'follow-toggle': { checked: true },
      'tail-select': { value: '100' },
      'times-select': {},
      'wrap-toggle': {},
      'log-status': { firstElementChild: {}, lastElementChild: {} },
      'log-filter': { value: '' },
      'log-retention': {},
      'log-empty': {},
    };
    for (const element of Object.values(elements)) element.addEventListener = () => {};
    const sources = [];
    const document = { getElementById: id => elements[id], visibilityState: 'visible', addEventListener: (_, seen) => { document.seen = seen; }, querySelector: () => shown ? { content: shown } : null };
    const waits = [];
    class EventSource {
      static CLOSED = 2;
      constructor(url) { this.url = url; this.listeners = {}; this.closed = false; sources.push(this); }
      addEventListener(name, callback) { this.listeners[name] = callback; }
      close() { this.closed = true; this.readyState = EventSource.CLOSED; }
    }
    vm.runInNewContext(source, {
      document, EventSource, TextEncoder,
      setTimeout: (run, wait, ...args) => waits.push({ wait, run: () => run(...args) }), clearTimeout() {},
      window: { addEventListener() {}, brineLogPrefs: { read: () => ({ tail: '100', times: 'local', wrap: true }) } },
      BrineUI: require('../internal/web/static/ui.js'), URL, location: { href: 'http://brine.test/' },
    });
    return { status: elements['log-status'], follow: elements['follow-toggle'], stream: sources[0], sources, waits, document };
  }
  const said = status => status.lastElementChild.textContent;
  const marked = status => status.firstElementChild.className;
  // A stack's page says which stack it shows with its stream too.
  assert.equal(new URL(harness('lab/web id1').stream.url, 'http://brine.test/').searchParams.get('_stack'), 'lab/web id1');
  {
    const { status, stream, waits, follow } = harness();
    assert.equal(said(status), 'connecting');
    assert.match(stream.url, /tail=100&follow=1$/);
    stream.onopen();
    assert.equal(said(status), 'live');
    assert.equal(marked(status), 'ui-mark ui-mark-ok');
    stream.listeners.done({ data: '' });
    assert.equal(said(status), 'ended');
    assert.equal(follow.checked, false);
    assert.equal(marked(status), 'ui-mark ui-mark-off');
    assert.equal(stream.closed, true);
    assert.equal(waits.length, 0);
  }
  for (const cut of [stream => stream.onerror(), stream => stream.listeners['stream-error']()]) {
    const { status, stream, sources, waits, document } = harness();
    stream.onopen();
    cut(stream);
    assert.equal(said(status), 'reconnecting');
    assert.equal(marked(status), 'ui-mark ui-mark-unknown');
    assert.equal(stream.closed, true);
    // Refused again and again, it asks less and less often, and never forgets that it is away.
    for (let i = 0; i < 6; i++) {
      waits.at(-1).run();
      sources.at(-1).onerror();
      assert.equal(said(status), 'reconnecting');
    }
    assert.deepEqual(waits.map(w => w.wait), [1000, 2000, 4000, 8000, 16000, 30000, 30000]);
    waits.at(-1).run();
    sources.at(-1).onopen();
    assert.equal(said(status), 'live');
    // A hidden page asks nothing until it is seen.
    document.visibilityState = 'hidden';
    cut(sources.at(-1));
    const [asked, waited] = [sources.length, waits.length];
    document.seen();
    assert.deepEqual([sources.length, waits.length], [asked, waited]);
    document.visibilityState = 'visible';
    document.seen();
    assert.equal(sources.length, asked + 1);
  }
});

// ---- Cleanup contracts: one theme file, one stylesheet pipeline, no runtime icon library ----

const ALIASES = /--(?:color-(?:bg|panel|raised|line|text|muted|dim|accent-contrast|accent)|status-(?:success|warning|error)|symbol-(?:success|warning|error|running)|backdrop|layer-(?:header|dialog|toast))(?![\w-])/;
const TIER1 = /--(?:n-(?:\d+|on-accent|on-solid)|hue-[a-z]+|accent-(?:sage|glacier|lilac|sand|rose|graphite)|syntax-[a-z]+|pal-[a-z-]+|font-stack-mono|selected-accent)(?![\w-])/;

// Source trees that can carry a CSS custom property reference. Third-party vendor bundles are skipped;
// the built stylesheet and editor are checked because they ship the same references.
function sourceFiles() {
  const skip = new Set(['node_modules', '.git', '.worktree', '.local', 'test-results', 'playwright-report', 'bin']);
  const out = [];
  (function walk(dir) {
    for (const entry of fs.readdirSync(path.join(root, dir), { withFileTypes: true })) {
      const name = path.posix.join(dir, entry.name);
      if (entry.isDirectory()) { if (!skip.has(entry.name)) walk(name); continue; }
      if (/\.(css|html|js|cjs|mjs|go|md|json)$/.test(name) && !name.endsWith('package-lock.json') && !name.endsWith('icons.json')) out.push(name);
    }
  })('.');
  return out.filter(file => !file.startsWith('internal/web/static/vendor/') || /\/(?:brine\.css|editor\.js)$/.test(file));
}

test('removed theme aliases are referenced nowhere, and theme.css no longer declares them', () => {
  for (const file of sourceFiles()) {
    if (file === 'tests/component-contract.test.cjs' || file === 'tests/ui-foundation.spec.js') continue; // these assert the aliases are absent
    assert.doesNotMatch(read(file), ALIASES, `${file}: references a removed legacy theme alias; use the tier-2 semantic token`);
  }
});

test('stylesheets use tier-2 semantic tokens, never tier-1 primitives', () => {
  for (const file of ownedCssFiles()) {
    assert.doesNotMatch(stripComments(read(file)), TIER1, `${file}: tier-1 primitive referenced; map it through a semantic token in theme.css`);
  }
  // Templates, Go and JS (inline styles, CodeMirror theme) follow the same rule. The Appearance
  // page previews each accent palette, so it is the one place allowed to name the accent steps.
  for (const file of sourceFiles().filter(f => /^internal\/.*\.(html|go|js)$/.test(f) && !f.includes('/static/vendor/') && !f.endsWith('_test.go') && f !== 'internal/web/templates/settings/appearance.html')) {
    assert.doesNotMatch(read(file), TIER1, `${file}: tier-1 primitive referenced`);
  }
});

test('Tailwind, runtime Lucide and the legacy stylesheets are gone', () => {
  for (const gone of ['tailwind.config.js', 'internal/web/assets/app.css', 'internal/web/assets/tailwind-utilities.css', 'internal/web/static/vendor/lucide.min.js',
    'internal/web/assets/css/legacy-pages.css', 'internal/web/assets/css/legacy-operations-desk.css']) {
    assert.ok(!fs.existsSync(path.join(root, gone)), `${gone} must not exist`);
  }
  const pkg = JSON.parse(read('package.json'));
  for (const [name, script] of Object.entries(pkg.scripts)) assert.doesNotMatch(script, /tailwind|lucide\.min|postcss/i, `package.json script ${name}`);
  const index = read('internal/web/assets/css/index.css');
  assert.doesNotMatch(index, /tailwind|legacy|utilities/i, 'index.css must import only owned files in base, components and pages');
  assert.match(index, /^@layer base, components, pages;$/m);
  assert.ok(read('Dockerfile').includes('@layer base,components,pages'), 'Dockerfile CSS check must match the layer order');
  for (const file of [...files('internal/web/templates', ['.html']), ...files('internal/web/static', ['.js']).filter(f => !f.includes('/vendor/')), ...files('internal/web', ['.go']).filter(f => !f.includes('/assets/'))]) {
    const source = read(file);
    assert.doesNotMatch(source, /data-lucide|lucide\.(?:createIcons|min)|vendor\/lucide/, `${file}: runtime Lucide`);
  }
  assert.doesNotMatch(read('internal/web/assets/css/components/toast.css'), /lucide/);
});

// A Tailwind-style utility is any class that names a single CSS property value. Templates, Go
// fragments and JS use Brine components or page classes instead.
const utilityClass = /^(?:-?(?:m|p)[trblxy]?-(?:\d|px|auto)[\d.]*|gap(?:-[xy])?-[\d.]+|space-[xy]-[\d.]+|text-(?:xs|sm|base|lg|xl|[2-9]xl|left|right|center|justify|error|muted|dim|foreground|accent|success|warning|info)|font-(?:mono|sans|serif|thin|light|normal|medium|semibold|bold)|bg-(?:canvas|panel|raised|transparent|accent)|border-(?:line|t|b|l|r|x|y)|(?:w|h|size)-[\d./]+|(?:min|max)-[wh]-\S+|flex(?:-(?:1|auto|none|row|col|wrap|nowrap|grow|shrink))?|inline-flex|grid(?:-cols-\d+|-rows-\d+)?|col-span-\d+|items-\S+|justify-\S+|self-\S+|place-\S+|hidden|block|inline|inline-block|relative|absolute|fixed|sticky|static|z-\d+|overflow-\S+|truncate|whitespace-\S+|break-\S+|uppercase|lowercase|capitalize|tracking-\S+|leading-\S+|rounded(?:-\S+)?|shadow(?:-\S+)?|cursor-\S+|opacity-\d+|transition(?:-\S+)?|duration-\d+|underline|ring(?:-\S+)?|outline(?:-\S+)?|(?:sm|md|lg|xl|hover|focus|dark|group-hover):\S+)$/;
test('templates, Go fragments and JS use no Tailwind utility classes', () => {
  const sources = [
    ...files('internal/web/templates', ['.html']),
    ...files('internal/web', ['.go']).filter(file => !file.includes('/assets/')),
    ...files('internal/web/static', ['.js']).filter(file => !file.includes('/vendor/')),
    'internal/auth/auth.go',
  ];
  for (const file of sources) {
    const source = read(file);
    // Skip dynamic Go template actions inside the attribute; check the literal tokens around them.
    const values = [
      ...[...source.matchAll(/\bclass\s*=\s*\\?["']([^"'<>]*)/g)].map(match => match[1]),
      ...[...source.matchAll(/(?:\.className\s*=|\.classList\.(?:add|remove|toggle|replace)\s*\()\s*(["'`])([^"'`]*)\1/g)].map(match => match[2]),
    ];
    for (const value of values) {
      for (const token of value.replace(/\{\{[^}]*\}\}|\$\{[^}]*\}|%[sdv]/g, ' ').split(/\s+/).filter(Boolean)) {
        assert.ok(!utilityClass.test(token), `${file}: Tailwind-style utility class "${token}"`);
      }
    }
  }
});

test('a script that finds the session gone goes to sign-in and back', async () => {
  const source = fs.readFileSync(path.join(__dirname, '../internal/web/static/ui.js'), 'utf8');
  const run = async response => {
    let went = '';
    const window = { URL, fetch: async () => response, location: { pathname: stackPath('web'), search: '?tab=history', hash: '#a', assign: to => { went = to; } } };
    require('node:vm').runInNewContext(source, { window, URL, module: {} });
    await window.fetch('/x');
    return went;
  };
  const back = '/login?signedout=1&next=' + encodeURIComponent(`${stackPath('web')}?tab=history#a`);
  const answer = (url, marked, redirected) => ({ url: 'http://brine.test' + url, redirected, headers: { get: () => (marked ? '1' : null) } });
  assert.equal(await run(answer('/api/webhooks/', true, false)), back);
  assert.equal(await run(answer('/login?next=%2Fx', false, true)), back);
  assert.equal(await run(answer('/api/webhooks/', false, false)), '');
});

test('Down and Teardown have icons of their own', () => {
  const page = read('internal/web/templates/ui/stack-actions.html');
  const icon = label => page.match(new RegExp(`"Label" "${label}" "Icon" "([a-z0-9-]+)"`))[1];
  assert.notEqual(icon('Down'), icon('Teardown'));
});

test('row actions are not faded: a faded Remove falls below the text contrast', () => {
  for (const file of cssFiles()) assert.doesNotMatch(stripComments(read(file)), /\.ui-row-actions\b[^{}]*\{[^}]*opacity/, file);
});

test('a summary gets the same focus ring as every other control', () => {
  const rule = stripComments(read('internal/web/assets/css/base.css')).match(/:where\(([^)]*)\):focus-visible/);
  for (const control of ['button', 'a', 'input', 'select', 'textarea', 'summary']) assert.ok(rule[1].split(/,\s*/).includes(control), control);
});

test('Restart does not look like Restore: it turns the other way', () => {
  for (const file of ['ui/stack-actions.html', 'ui/stack-containers.html', 'containers/detail.html']) assert.doesNotMatch(read(`internal/web/templates/${file}`), /icon "rotate-ccw"/, file);
});

test('every question is asked in Brine\'s own dialog', () => {
  for (const file of fs.readdirSync(path.join(root, 'internal/web/templates'), { recursive: true }).filter(name => name.endsWith('.html'))) {
    for (const [tag] of read(`internal/web/templates/${file}`).matchAll(/<(?:button|form|a)\b[^>]*hx-confirm=[^>]*/g)) assert.match(tag, /data-ask="/, file);
  }
});
