// Every whole recipe that the pages show passes `dill validate`.   DILL=/path/to/dill node scripts/recipes.mjs
import { execFile } from 'node:child_process';
import { globSync, mkdirSync, mkdtempSync, readFileSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { promisify } from 'node:util';

const dill = process.env.DILL ?? 'dill';
const { version } = JSON.parse(readFileSync('site.json', 'utf8'));
const root = mkdtempSync(path.join(tmpdir(), 'recipes-'));
const recipes = [];
for (const page of globSync('src/content/docs/**/*.{md,mdx}')) {
  const folder = path.join(root, page.replace(/\W+/g, '-'));
  // Indented blocks are in a list.
  const blocks = [...readFileSync(page, 'utf8').matchAll(/^([ ]*)```pkl(?: title="([^"]+)")?\n([\s\S]*?)^\1```/gm)];
  for (const [i, [, indent, title, text]] of blocks.entries()) {
    const whole = /^\s*(import .*\n)*\s*amends /.test(text);
    // Files with a folder in their name belong together, as an example of several files.
    const file = path.join(folder, title?.includes('/') ? title : `${i}/compose.pkl`);
    mkdirSync(path.dirname(file), { recursive: true });
    writeFileSync(file, text.replaceAll(new RegExp(`^${indent}`, 'gm'), '').replaceAll('%VERSION%', version));
    if (whole && path.basename(file) === 'compose.pkl' && !text.includes('"brine:settings"')) recipes.push({ page, file, line: text.trim().split('\n').find((l) => l.startsWith('name')) ?? '' });
  }
}
const run = promisify(execFile);
const wrong = [];
const queue = [...recipes];
await Promise.all(Array.from({ length: 4 }, async () => {
  for (let r; (r = queue.pop());) {
    try { await run(dill, ['-f', r.file, 'validate'], { env: { ...process.env, DILL_VAR_DOMAIN: 'notes.example.com', NO_COLOR: '1' } }); } catch (e) { wrong.push(`${r.page} (${r.line}):\n${e.stderr || e.message}`); }
  }
}));
for (const line of wrong) console.error(line);
console.log(`${recipes.length} recipes, ${wrong.length} refused`);
process.exit(wrong.length ? 1 : 0);
