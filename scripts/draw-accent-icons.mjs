// Draws Brine's icon, "b." in IBM Plex Mono SemiBold, in each accent of theme.css as the pictures
// of internal/web/static/phone, which are kept in Git. Run it by hand when an accent changes:
// node scripts/draw-accent-icons.mjs
import { readFileSync, writeFileSync } from 'node:fs';
import { chromium } from '@playwright/test';

const root = new URL('../internal/web/static/', import.meta.url);
// The dark theme's accents: they show on a light and on a dark tab bar.
const dark = readFileSync(new URL('theme.css', root), 'utf8').split(':root[data-theme="light"]')[0];
const accents = [...dark.matchAll(/--accent-(\w+): (#\w+);/g)];
const ink = dark.match(/--n-on-accent: (#\w+);/)[1];
const letter = 'M69 740H197V425H204Q225 472 262 500Q298 528 358 528Q402 528 438 512Q475 495 501 462Q527 428 541 377Q555 326 555 258Q555 190 541 139Q527 88 501 54Q475 21 438 4Q402 -12 358 -12Q298 -12 262 16Q225 44 204 91H197V0H69ZM304 90Q360 90 390 124Q421 158 421 217V299Q421 358 390 392Q360 426 304 426Q260 426 228 404Q197 383 197 339V177Q197 133 228 112Q260 90 304 90Z';
const dot = 'M300 -11Q248 -11 226 11Q204 33 204 65V95Q204 127 226 149Q248 171 300 171Q352 171 374 149Q396 127 396 95V65Q396 33 374 11Q352 -11 300 -11Z';

// Size, corner and height of the letter, in parts of the picture. A phone cuts the last two to its own shape.
const pictures = { '192': [192, 0.17, 0.586], '512': [512, 0.17, 0.586], 'maskable-512': [512, 0, 0.5], 'touch': [180, 0, 0.55] };
const draw = (accent, corner, height) => {
  const scale = height * 512 / 752; // the letter is 752 units high, and with its dot 748 wide
  return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 512 512"><rect width="512" height="512" rx="${corner * 512}" fill="${accent}"/><g fill="${ink}" transform="translate(${256 - 443 * scale} ${256 + 364 * scale}) scale(${scale} ${-scale})"><path d="${letter}"/><path transform="translate(421 0)" d="${dot}"/></g></svg>`;
};

const browser = await chromium.launch();
const page = await browser.newPage();
for (const [, name, accent] of accents) {
  for (const [kind, [size, corner, height]] of Object.entries(pictures)) {
    await page.setViewportSize({ width: size, height: size });
    await page.setContent(`<style>html,body{margin:0;background:none}svg{display:block;width:100vw}</style>${draw(accent, corner, height)}`);
    writeFileSync(new URL(`phone/${name}-${kind}.png`, root), await page.screenshot({ omitBackground: true }));
  }
  const manifest = name === 'sage' ? 'app' : name;
  writeFileSync(new URL(`phone/${manifest}.webmanifest`, root), JSON.stringify({
    id: '/', name: 'Brine', short_name: 'Brine', start_url: '/', scope: '/', display: 'standalone', background_color: '#000000', theme_color: '#171717',
    icons: ['192', '512', 'maskable-512'].map(kind => ({ src: `/static/phone/${name}-${kind}.png`, sizes: `${pictures[kind][0]}x${pictures[kind][0]}`, type: 'image/png', ...(kind.startsWith('maskable') && { purpose: 'maskable' }) })),
  }, null, 1) + '\n');
}
await browser.close();
