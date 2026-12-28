// What the pages may write beside plain Markdown:
//   %VERSION%                      the release in site.json, in text and code
//   ![What it shows](shot:name)    public/shots/name-light.webp and name-dark.webp, the one of the reader's theme
//   [Hosts](/hosts/add/)           a page of this site, without the /brine in front
import { existsSync, readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import sharp from 'sharp';

const root = new URL('../', import.meta.url);
const { version } = JSON.parse(readFileSync(new URL('site.json', root), 'utf8'));

function each(node, visit) {
  visit(node);
  for (const child of node.children ?? []) each(child, visit);
}

export const release = () => (tree) => each(tree, (node) => {
  if (typeof node.value === 'string') node.value = node.value.replaceAll('%VERSION%', version);
  if (typeof node.url === 'string') node.url = node.url.replaceAll('%VERSION%', version);
});

export const pages = ({ base }) => (tree) => each(tree, (node) => {
  const href = node.properties?.href;
  if (typeof href === 'string' && href.startsWith('/') && !href.startsWith(`${base}/`)) node.properties.href = base + href;
});

export const shots = ({ base }) => async (tree) => {
  const found = [];
  each(tree, (node) => {
    if (node.tagName === 'img' && String(node.properties.src).startsWith('shot:')) found.push(node);
  });
  for (const node of found) {
    const name = node.properties.src.slice('shot:'.length);
    const alt = node.properties.alt;
    const images = [];
    for (const theme of ['light', 'dark']) {
      const file = new URL(`public/shots/${name}-${theme}.webp`, root);
      if (!existsSync(file)) continue;
      const { width, height } = await sharp(fileURLToPath(file)).metadata();
      const src = `${base}/shots/${name}-${theme}.webp`;
      images.push({ type: 'element', tagName: 'a', properties: { href: src, className: ['shot', `shot-${theme}`] }, children: [
        // Taken at two pixels for each one that it shows.
        { type: 'element', tagName: 'img', properties: { src, alt, width: Math.round(width / 2), height: Math.round(height / 2), loading: 'lazy', decoding: 'async' }, children: [] },
      ] });
    }
    node.tagName = 'span';
    node.properties = { className: images.length === 2 ? ['shots'] : ['shots', 'shot-missing'] };
    node.children = images.length === 2 ? images : [{ type: 'text', value: `Missing picture: ${name}` }];
  }
};
