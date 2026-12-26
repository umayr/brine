// Collects the Lucide icon names Brine uses and writes the inline-SVG data the Go
// `icon` template function embeds (internal/web/static/vendor/icons.json).
// Names come from: icon "name" calls, "Icon" "name" dict entries, the "icon" of the built-in apps and ready-made
// stacks, and EXTRA below.
// Unknown names fail the build. Lucide is a build-time source only; nothing ships it.
import { readFileSync, readdirSync, writeFileSync, existsSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const root = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const lucide = join(root, 'node_modules/lucide/dist/esm/icons');
const out = join(root, 'internal/web/static/vendor/icons.json');

// Icons referenced indirectly (data-driven, from JS, or reserved for the redesign).
const EXTRA = [
  'arrow-right', 'braces', 'check', 'chevron-down', 'chevron-right', 'chevron-up', 'circle-check', 'circle-help',
  'circle-minus', 'circle-x', 'clock-3', 'columns-3', 'command', 'copy', 'corner-down-left', 'download',
  'file-code', 'file-diff', 'git-branch', 'history', 'info', 'layers', 'loader-circle', 'log-out', 'minus',
  'pause', 'pencil', 'play', 'plus', 'refresh-cw', 'rotate-ccw', 'save', 'search', 'settings', 'square',
  'star', 'trash-2', 'triangle-alert', 'upload', 'x',
];

function* walk(dir) {
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) { if (entry.name !== 'vendor') yield* walk(path); }
    else yield path;
  }
}
const sources = [
  ...walk(join(root, 'internal/web/templates')),
  ...walk(join(root, 'internal/web/static')),
  ...[...walk(join(root, 'internal/web')), ...walk(join(root, 'internal/auth'))].filter(f => /\.(go|js)$/.test(f) && !f.endsWith('_test.go') && !f.includes('/static/') && !f.includes('/templates/')),
].filter(f => /\.(html|go|js)$/.test(f) && !f.endsWith('_test.go'));

const patterns = [
  /\bicon\s+"([a-z0-9-]+)"/g,
  /"Icon"\s+"([a-z0-9-]+)"/g,
];
const names = new Set(EXTRA);
for (const file of new Set(sources)) {
  const text = readFileSync(file, 'utf8');
  for (const pattern of patterns) for (const match of text.matchAll(pattern)) names.add(match[1]);
}

for (const dir of ['internal/catalog/apps', 'internal/recipes/files']) {
  for (const file of walk(join(root, dir))) if (file.endsWith('.json')) names.add(JSON.parse(readFileSync(file, 'utf8')).icon);
}

// Lucide renames icons and keeps the old names as aliases (e.g. check-circle).
const aliases = new Map();
for (const line of readFileSync(join(lucide, '../iconsAndAliases.js'), 'utf8').split('\n')) {
  const file = line.match(/from '\.\/icons\/([a-z0-9-]+)\.js'/)?.[1];
  if (file) for (const match of line.matchAll(/default as (\w+)/g)) aliases.set(match[1], file);
}
const pascal = name => name.replace(/(^|-)([a-z0-9])/g, (_, __, c) => c.toUpperCase());
const esc = value => String(value).replace(/&/g, '&amp;').replace(/"/g, '&quot;').replace(/</g, '&lt;');
const icons = {};
const missing = [];
for (const name of [...names].sort()) {
  let file = join(lucide, `${name}.js`);
  if (!existsSync(file) && aliases.has(pascal(name))) file = join(lucide, `${aliases.get(pascal(name))}.js`);
  if (!existsSync(file)) { missing.push(name); continue; }
  const { default: node } = await import(pathToFileURL(file).href);
  icons[name] = node[2].map(([tag, attrs]) => `<${tag} ${Object.entries(attrs).map(([k, v]) => `${k}="${esc(v)}"`).join(' ')}/>`).join('');
}
if (missing.length) {
  console.error(`build-icons: unknown Lucide icon(s): ${missing.join(', ')}`);
  process.exit(1);
}
writeFileSync(out, JSON.stringify(icons, null, 1) + '\n');
console.log(`build-icons: ${Object.keys(icons).length} icons -> ${out.replace(root + '/', '')}`);
