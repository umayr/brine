// Takes the pictures of the documentation site from the lab of demo/up.sh:
//   npm run shots                 every picture of demo/shots.json
//   npm run shots -- plan editor  only those
// Each is taken light and dark, at two pixels for each one, into public/shots/.
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { chromium } from 'playwright';
import sharp from 'sharp';
import { pictures } from './pictures.mjs';

const root = new URL('../', import.meta.url);
const list = JSON.parse(readFileSync(new URL('demo/shots.json', root), 'utf8'));
const lab = JSON.parse(readFileSync(new URL('demo/state/credentials.json', root), 'utf8'));
const out = new URL('public/shots/', root);
const WIDTH = 1200;
const MAX_HEIGHT = 900;
const MARGIN = 24;

const wanted = process.argv.slice(2);
const unknown = [...wanted, ...Object.keys(pictures)].filter((name) => !(name in list));
const untaken = (wanted.length ? wanted : Object.keys(list)).filter((name) => !(name in pictures));
if (unknown.length || untaken.length) {
  console.error(`demo: not in shots.json: ${unknown.join(', ') || 'none'}; no way to take: ${untaken.join(', ') || 'none'}`);
  process.exit(1);
}
mkdirSync(out, { recursive: true });

// The pointer, carets and movement stay out of the pictures.
const QUIET = `*, *::before, *::after { caret-color: transparent !important; transition: none !important; animation: none !important; }
  ::-webkit-scrollbar { display: none; }`;

async function settle(page) {
  await page.waitForLoadState('load');
  await page.evaluate(() => document.fonts.ready);
  // Parts that a page fetches after itself: htmx requests, skeletons, busy regions.
  await page.waitForFunction(() => ![...document.querySelectorAll('.htmx-request:not(button), [aria-busy="true"], .ui-skeleton')]
    .some((e) => e.checkVisibility()), null, { timeout: 30_000 });
  await page.waitForTimeout(700);
}

/** A signed-in page of one theme; `go` opens an address of the lab and waits for it. */
async function open(browser, theme, state, size = {}) {
  const context = await browser.newContext({
    baseURL: lab.url, colorScheme: theme, deviceScaleFactor: 2, reducedMotion: 'reduce',
    locale: 'en-GB', timezoneId: 'Europe/Berlin', viewport: { width: WIDTH, height: MAX_HEIGHT },
    storageState: state, ignoreHTTPSErrors: true, ...size,
  });
  const page = await context.newPage();
  page.setDefaultTimeout(20_000);
  page.go = async (path) => {
    await page.goto(path);
    await page.addStyleTag({ content: QUIET });
    await settle(page);
  };
  page.settle = () => settle(page);
  return page;
}

async function signIn(browser) {
  const page = await open(browser, 'light');
  await page.goto('/login');
  // With a sign-in provider the owner's password is one click further.
  await page.getByText('Use the owner password').click();
  await page.fill('input[name="user"]', lab.user);
  await page.fill('input[name="password"]', lab.password);
  await Promise.all([page.waitForURL((url) => !url.pathname.startsWith('/login')), page.click('button[type="submit"]')]);
  const state = await page.context().storageState();
  await page.context().close();
  return state;
}

/** The lab's pi is an engine in a container and names its system so; a Pi would not. */
async function dress(page) {
  await page.evaluate(() => {
    const walk = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
    for (let node = walk.nextNode(); node; node = walk.nextNode()) {
      const text = node.nodeValue.replace(/Alpine Linux v[\d.]+ \(containerized\)/gi, 'Debian GNU/Linux 13 (trixie)')
        .replace(/http:\/\/localhost:8080/g, 'https://brine.example.com');
      if (text !== node.nodeValue) node.nodeValue = text;
    }
    for (const field of document.querySelectorAll('input')) {
      if (field.value.includes('http://localhost:8080')) field.value = field.value.replaceAll('http://localhost:8080', 'https://brine.example.com');
    }
  });
}

/**
 * The part of the page to keep: the box around `parts` with even space, at most
 * MAX_HEIGHT high. Without parts, the window as it is.
 */
async function frame(page, shot = {}) {
  const { parts = 'main > *', margin = MARGIN, height = MAX_HEIGHT, window } = shot;
  if (window) return { x: 0, y: 0, ...page.viewportSize(), ...window };
  const size = page.viewportSize();
  const boxes = [];
  for (const part of [parts].flat()) {
    const locator = typeof part === 'string' ? page.locator(part) : part;
    await locator.first().waitFor({ state: 'visible' });
    for (const each of await locator.all()) {
      const box = await each.boundingBox();
      // Not what only a screen reader gets, one pixel large.
      if (box && box.width > 2 && box.height > 2) boxes.push(box);
    }
  }
  const left = Math.max(0, Math.min(...boxes.map((b) => b.x)) - margin);
  const top = Math.max(0, Math.min(...boxes.map((b) => b.y)) - margin);
  const right = Math.min(size.width, Math.max(...boxes.map((b) => b.x + b.width)) + margin);
  const bottom = Math.max(...boxes.map((b) => b.y + b.height)) + margin;
  return { x: left, y: top, width: right - left, height: Math.min(height, bottom - top) };
}

/** Flat pages are often smaller without loss than with; else the best quality under 150 KB. */
async function write(png, name, theme) {
  const encode = (options) => sharp(png).webp({ effort: 6, ...options }).toBuffer();
  let data = await encode({ quality: 86, smartSubsample: true });
  const exact = await encode({ lossless: true });
  if (exact.length < data.length) data = exact;
  for (const quality of [80, 74, 66]) {
    if (data.length < 150_000) break;
    data = await encode({ quality, smartSubsample: true });
  }
  const { width, height } = await sharp(data).metadata();
  writeFileSync(new URL(`${name}-${theme}.webp`, out), data);
  return `${width / 2}x${height / 2} ${Math.round(data.length / 1000)} KB${data === exact ? ' lossless' : ''}`;
}

const started = Date.now();
const browser = await chromium.launch();
const state = await signIn(browser);
const failed = [];
for (const [name, take] of Object.entries(pictures)) {
  if (wanted.length && !wanted.includes(name)) continue;
  for (const theme of ['light', 'dark']) {
    const at = Date.now();
    let page;
    try {
      page = await open(browser, theme, take.signedOut ? undefined : state, take.context);
      const shot = await take({ page, browser, theme, state, lab }) ?? {};
      // Nothing hovered and nothing focused, unless the picture is about that.
      if (!shot.keepFocus) await page.evaluate(() => document.activeElement?.blur());
      if (!shot.keepPointer) await page.mouse.move(0, 0);
      await dress(page);
      await page.waitForTimeout(150);
      const clip = await frame(page, shot);
      const png = await page.screenshot({ clip, fullPage: true, animations: 'disabled', scale: 'device' });
      console.log(`${name} ${theme}: ${await write(png, name, theme)} (${((Date.now() - at) / 1000).toFixed(1)}s)`);
      await shot.after?.();
    } catch (error) {
      failed.push(`${name} ${theme}`);
      console.error(`${name} ${theme}: ${error.message.split('\n').slice(0, 6).join('\n  ')}`);
      await page?.screenshot({ path: new URL(`demo/state/failed-${name}-${theme}.png`, root).pathname }).catch(() => {});
    } finally {
      await page?.context().close();
    }
  }
}
await browser.close();
console.log(`${Math.round((Date.now() - started) / 1000)}s${failed.length ? `, failed: ${failed.join(', ')}` : ''}`);
process.exit(failed.length ? 1 : 0);
