// Writes what a phone needs to put Brine on its home screen: the web app manifest and its icons, into
// internal/web/static/vendor. An icon is the mark of the sign-in page, "b." in IBM Plex Mono on the accent, in the
// colours of the default (dark) theme. The colours and the glyphs are read from the files the pages use.
import { readFileSync, writeFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { crc32, deflateSync } from 'node:zlib';

const root = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const stat = join(root, 'internal/web/static');
const out = join(stat, 'vendor');

// The dark theme comes first in theme.css.
const theme = readFileSync(join(stat, 'theme.css'), 'utf8');
function token(name) {
  const hex = theme.match(new RegExp(`${name}:\\s*(#[0-9a-fA-F]{6});`))?.[1];
  if (!hex) throw new Error(`build-app-icons: theme.css has no ${name}`);
  return hex;
}
const rgb = hex => [1, 3, 5].map(i => parseInt(hex.slice(i, i + 2), 16));

// Just enough of TrueType for two simple glyphs.
const font = readFileSync(join(stat, 'fonts/IBMPlexMono-SemiBold.ttf'));
const tables = {};
for (let i = 0; i < font.readUInt16BE(4); i++) {
  const at = 12 + i * 16;
  tables[font.toString('latin1', at, at + 4)] = font.readUInt32BE(at + 8);
}
function glyphID(code) {
  const { cmap } = tables;
  for (let i = 0; i < font.readUInt16BE(cmap + 2); i++) {
    const sub = cmap + font.readUInt32BE(cmap + 8 + i * 8);
    if (font.readUInt16BE(sub) !== 4) continue;
    const size = font.readUInt16BE(sub + 6);
    for (let s = 0; s < size; s += 2) {
      const start = font.readUInt16BE(sub + 16 + size + s);
      if (code < start || code > font.readUInt16BE(sub + 14 + s)) continue;
      const delta = font.readUInt16BE(sub + 16 + size * 2 + s);
      const rangeAt = sub + 16 + size * 3 + s;
      const range = font.readUInt16BE(rangeAt);
      const id = range ? font.readUInt16BE(rangeAt + range + (code - start) * 2) : code;
      return (id + delta) & 0xffff;
    }
  }
  throw new Error(`build-app-icons: the font has no character ${code}`);
}
// The contours of a glyph, each a polygon in font units.
function contours(id) {
  const long = font.readInt16BE(tables.head + 50) === 1;
  const offset = long ? font.readUInt32BE(tables.loca + id * 4) : font.readUInt16BE(tables.loca + id * 2) * 2;
  let at = tables.glyf + offset;
  const count = font.readInt16BE(at);
  if (count < 1) throw new Error('build-app-icons: the mark needs simple glyphs');
  at += 10;
  const ends = Array.from({ length: count }, (_, i) => font.readUInt16BE(at + i * 2));
  at += count * 2;
  at += 2 + font.readUInt16BE(at);
  const flags = [];
  while (flags.length <= ends[count - 1]) {
    const flag = font[at++];
    flags.push(flag);
    if (flag & 8) for (let n = font[at++]; n > 0; n--) flags.push(flag);
  }
  const axis = (short, same) => {
    let v = 0;
    return flags.map(flag => {
      if (flag & short) v += flag & same ? font[at++] : -font[at++];
      else if (!(flag & same)) { v += font.readInt16BE(at); at += 2; }
      return v;
    });
  };
  const xs = axis(2, 16);
  const ys = axis(4, 32);
  const mid = (a, b) => [(a[0] + b[0]) / 2, (a[1] + b[1]) / 2];
  return ends.map((end, c) => {
    const points = [];
    for (let i = c ? ends[c - 1] + 1 : 0; i <= end; i++) points.push({ p: [xs[i], ys[i]], on: flags[i] & 1 });
    // Start on the curve; two control points in a row have a point of the curve halfway.
    const first = points.findIndex(point => point.on);
    const ring = [...points.slice(first), ...points.slice(0, first + 1)];
    const line = [ring[0].p];
    let control = null;
    const curve = to => {
      const from = line[line.length - 1];
      for (let t = 1; t <= 16; t++) {
        const u = t / 16;
        line.push([0, 1].map(k => (1 - u) ** 2 * from[k] + 2 * (1 - u) * u * control[k] + u ** 2 * to[k]));
      }
    };
    for (const { p, on } of ring.slice(1)) {
      if (on) { if (control) curve(p); else line.push(p); control = null; }
      else { if (control) curve(mid(control, p)); control = p; }
    }
    return line;
  });
}

// "b." set as the font sets it, then measured, so that it can be centred by its ink.
const units = font.readUInt16BE(tables.head + 18);
let pen = 0;
const mark = [...'b.'].flatMap(char => {
  const id = glyphID(char.codePointAt(0));
  const shape = contours(id).map(line => line.map(([x, y]) => [x + pen, y]));
  const metrics = font.readUInt16BE(tables.hhea + 34);
  pen += font.readUInt16BE(tables.hmtx + Math.min(id, metrics - 1) * 4);
  return shape;
});
const span = k => [Math.min(...mark.flat().map(p => p[k])), Math.max(...mark.flat().map(p => p[k]))];
const [left, right] = span(0);
const [bottom, top] = span(1);

// size pixels square; em is the font size and radius the corners', both as parts of the side.
function icon(size, em, radius) {
  const n = 4; // samples per pixel, each way
  const side = size * n;
  const scale = (em * side) / units;
  const edges = mark.flatMap(line => line.map((p, i) => [p, line[(i + 1) % line.length]].map(([x, y]) => [
    side / 2 + (x - (left + right) / 2) * scale, side / 2 - (y - (bottom + top) / 2) * scale,
  ])));
  const ink = new Uint8Array(side * side);
  for (let row = 0; row < side; row++) {
    const y = row + 0.5;
    const cuts = edges.filter(([a, b]) => (a[1] <= y) !== (b[1] <= y))
      .map(([a, b]) => [a[0] + ((y - a[1]) / (b[1] - a[1])) * (b[0] - a[0]), b[1] > a[1] ? 1 : -1])
      .sort((a, b) => a[0] - b[0]);
    let winding = 0;
    for (let i = 0; i < cuts.length - 1; i++) {
      winding += cuts[i][1];
      if (winding) ink.fill(1, row * side + Math.round(cuts[i][0]), row * side + Math.round(cuts[i + 1][0]));
    }
  }
  const back = rgb(token('--accent-sage'));
  const fore = rgb(token('--n-on-accent'));
  const r = radius * side;
  const inside = (x, y) => Math.hypot(Math.max(r - x, x - (side - r), 0), Math.max(r - y, y - (side - r), 0)) <= r;
  // One filter byte before each row, then RGBA.
  const raw = Buffer.alloc(size * (size * 4 + 1));
  for (let py = 0; py < size; py++) {
    for (let px = 0; px < size; px++) {
      let covered = 0;
      let inked = 0;
      for (let y = py * n; y < (py + 1) * n; y++) {
        for (let x = px * n; x < (px + 1) * n; x++) {
          if (!inside(x + 0.5, y + 0.5)) continue;
          covered++;
          inked += ink[y * side + x];
        }
      }
      const at = py * (size * 4 + 1) + 1 + px * 4;
      for (let k = 0; k < 3; k++) raw[at + k] = covered ? Math.round(back[k] + (fore[k] - back[k]) * (inked / covered)) : 0;
      raw[at + 3] = Math.round((covered / n ** 2) * 255);
    }
  }
  const chunk = (type, data) => {
    const body = Buffer.concat([Buffer.from(type, 'latin1'), data]);
    const framed = Buffer.alloc(body.length + 8);
    framed.writeUInt32BE(data.length, 0);
    body.copy(framed, 4);
    framed.writeUInt32BE(crc32(body), body.length + 4);
    return framed;
  };
  const header = Buffer.alloc(13);
  header.writeUInt32BE(size, 0);
  header.writeUInt32BE(size, 4);
  header.set([8, 6], 8); // eight bits, RGBA
  return Buffer.concat([Buffer.from('89504e470d0a1a0a', 'hex'), chunk('IHDR', header), chunk('IDAT', deflateSync(raw, { level: 9 })), chunk('IEND', Buffer.alloc(0))]);
}

// The mark has slightly round corners. A phone cuts its own shape out of the other two, which are therefore filled to
// the edges; Android's may cut all but the middle 80%, so there the letters are smaller.
const icons = {
  'app-icon-192.png': icon(192, 0.58, 1 / 6),
  'app-icon-512.png': icon(512, 0.58, 1 / 6),
  'app-icon-maskable-512.png': icon(512, 0.5, 0),
  'apple-touch-icon.png': icon(180, 0.58, 0),
};
for (const [name, data] of Object.entries(icons)) writeFileSync(join(out, name), data);

const src = name => `/static/vendor/${name}`;
writeFileSync(join(out, 'app.webmanifest'), JSON.stringify({
  id: '/',
  name: 'Brine',
  short_name: 'Brine',
  start_url: '/',
  scope: '/',
  display: 'standalone',
  background_color: token('--n-0'),
  theme_color: token('--n-1'),
  icons: [
    { src: src('app-icon-192.png'), sizes: '192x192', type: 'image/png' },
    { src: src('app-icon-512.png'), sizes: '512x512', type: 'image/png' },
    { src: src('app-icon-maskable-512.png'), sizes: '512x512', type: 'image/png', purpose: 'maskable' },
  ],
}, null, 1) + '\n');
console.log(`build-app-icons: manifest and ${Object.keys(icons).length} icons -> ${out.replace(root + '/', '')}`);
