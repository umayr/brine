// After a build: every link inside the site has its page and heading, every picture is there, and every page is in the
// sidebar. BRINE_DRAFT=1 lets pictures be missing while pages are written.
import { globSync, readFileSync, existsSync } from 'node:fs';
import path from 'node:path';

const base = '/brine/';
const pages = new Map(globSync('dist/**/*.html').map((file) => {
  const html = readFileSync(file, 'utf8');
  return [base + path.relative('dist', file).replace(/index\.html$/, ''), { file, html, ids: new Set([...html.matchAll(/\sid="([^"]+)"/g)].map((m) => m[1])) }];
}));
const wrong = new Set();
const main = (html) => html.slice(html.indexOf('<main'), html.indexOf('</main>'));
for (const [address, page] of pages) {
  for (const [, link] of page.html.matchAll(/\s(?:href|src)="([^"]+)"/g)) {
    if (/^(https?:|mailto:|data:)/.test(link)) continue;
    const to = new URL(link.replaceAll('&amp;', '&'), `https://x${address}`);
    const target = decodeURIComponent(to.pathname);
    if (pages.has(target)) {
      const id = decodeURIComponent(to.hash.slice(1));
      if (id && !pages.get(target).ids.has(id)) wrong.add(`${address}: no heading ${link}`);
    } else if (!target.startsWith(base) || !existsSync(path.join('dist', target.slice(base.length)))) wrong.add(`${address}: broken link ${link}`);
  }
  if (!process.env.BRINE_DRAFT) for (const [, name] of page.html.matchAll(/Missing picture: ([\w-]+)/g)) wrong.add(`${address}: no picture ${name}`);
  if (/%VERSION%/.test(page.html)) wrong.add(`${address}: %VERSION% is left`);
  if (address !== base && !address.endsWith('404.html') && !pages.get(base + 'start/install/')?.html.includes(`href="${address}"`)) wrong.add(`${address}: not in the sidebar`);
  if (!main(page.html)) wrong.add(`${address}: no main part`);
}
for (const line of [...wrong].sort()) console.error(line);
console.log(`${pages.size} pages, ${wrong.size} problems`);
process.exit(wrong.size ? 1 : 0);
