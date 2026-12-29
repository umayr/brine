#!/usr/bin/env node
// Is the documentation (branch `site`) ready for this release? It must be written for the version, and have every page and
// heading that Brine, Dill and the README link to, and the commands that the tests run.   [SITE=branch] node scripts/site-check.mjs [v1.2.3]
import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';

const git = (...args) => execFileSync('git', args, { encoding: 'utf8', maxBuffer: 1 << 26, stdio: ['ignore', 'pipe', 'ignore'] });
const SITE = 'https://brine.umayr.ca/';
const wanted = process.argv[2]?.replace(/^v/, '');
const wrong = [];

const ref = process.env.SITE ?? 'FETCH_HEAD';
if (!process.env.SITE) git('fetch', '--quiet', '--depth=1', 'origin', 'site');
const read = (file) => { try { return git('show', `${ref}:${file}`); } catch { return null; } };
const { version } = JSON.parse(read('site.json'));
if (wanted && version !== wanted) wrong.push(`The documentation is for ${version}, not ${wanted}: bring the branch site up to date, with site.json`);

const slug = (heading) => heading.toLowerCase().replace(/[^\p{L}\p{N}\s_-]/gu, '').trim().replace(/\s/g, '-');
const links = new Set(git('grep', '-hoE', `${SITE}[a-z0-9/_-]*(#[a-z0-9_-]+)?`, '--', '.', ':!internal/web/static/vendor').split('\n').filter(Boolean));
// The editor makes these from parts.
const sections = /SECTION = \{([^}]*)\}/.exec(readFileSync('internal/web/assets/editor/help.js', 'utf8'))[1];
for (const [, id] of sections.matchAll(/'([a-z-]+)'/g)) links.add(`${SITE}recipes/fields/#${id}`);
for (const link of links) {
  const [page, id] = link.slice(SITE.length).split('#');
  if (!page) continue;
  const file = `src/content/docs/${page.replace(/\/$/, '')}.md`;
  const text = read(file) ?? read(`${file}x`);
  if (text === null) wrong.push(`No page ${link}`);
  else if (id && !text.split('\n').some((line) => /^#{2,3} /.test(line) && slug(line.replace(/^#+ /, '')) === id)) wrong.push(`No heading ${link}`);
}
// The end-to-end tests run the commands that the guide on saving data gives.
const commands = JSON.parse(execFileSync('python3', ['-c', 'import json, sys; sys.path.insert(0, "tests/e2e"); import cases; print(json.dumps([cases.GUIDE_SAVE, cases.GUIDE_REMOVE]))'], { encoding: 'utf8' }));
const guide = read('src/content/docs/backups/data.md') ?? '';
for (const command of commands) if (!guide.includes(`"${command}"`)) wrong.push(`${SITE}backups/data/ lacks the command that the tests run: ${command}`);
for (const line of wrong) console.error(line);
console.log(`${links.size} links to the documentation of ${version}, ${wrong.length} problems`);
process.exit(wrong.length ? 1 : 0);
