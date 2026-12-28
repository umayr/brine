const { test, expect } = require('@playwright/test');
const { execFileSync } = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
import { stackPath, webStackPath } from './helpers/stack.cjs';

// A catalog app's newer recipe, offered to a stack made from it. The catalog is
// a repository of this test's own, on the machine the fixture runs on.
const base = process.env.BRINE_NEWER_BASE_URL;
const overflow = page => page.evaluate(() => document.documentElement.scrollWidth - innerWidth);
const variants = [['light', 1440], ['dark', 390], ['dark', 1440], ['light', 390]];

const port = { name: 'port', label: 'Port', type: 'port', variable: 'PORT', default: '8080', required: true };
const title = { name: 'title', label: 'Title', type: 'text', variable: 'TITLE', default: 'My notes', required: true };
const recipe = (image, extra = '') => `amends "package://github.com/umayr/dill/releases/download/dill@0.20.0/dill@0.20.0#/Compose.pkl"

import "dill:helpers" as dill

name = "my-app"

services {
  ["app"] {
    image = "${image}"
    ports { ["web"] { target = 80; published = dill.required("PORT").toInt() } }
    restart = "unless-stopped"
  }
}
${extra}`;

let repo, cookies;
const git = (...args) => execFileSync('git', ['-C', repo, '-c', 'user.name=t', '-c', 'user.email=t@example.com', '-c', 'commit.gpgsign=false', ...args], { stdio: 'pipe' });
function publish(inputs, pkl) {
  fs.mkdirSync(path.join(repo, 'notes'), { recursive: true });
  fs.writeFileSync(path.join(repo, 'notes/app.json'), JSON.stringify({ format: 1, name: 'Notes', about: 'A synthetic app.', inputs }));
  fs.writeFileSync(path.join(repo, 'notes/compose.pkl'), pkl);
  git('add', '-A');
  git('commit', '-qm', 'app');
}

async function signIn(page) {
  if (cookies) return page.context().addCookies(cookies);
  await page.goto(`${base}/login?next=%2Fstacks`);
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL('**/stacks');
  cookies = await page.context().cookies();
}

test.describe.configure({ mode: 'serial' });

test.beforeAll(async ({ browser }) => {
  test.setTimeout(120_000);
  repo = fs.mkdtempSync(path.join(os.tmpdir(), 'brine-catalog-'));
  git('init', '-q', '-b', 'main');
  publish([port], recipe('notes:1'));
  const page = await browser.newPage();
  await signIn(page);
  await page.goto(`${base}/settings/catalogs`);
  await page.getByLabel('Git URL').fill(repo);
  await page.getByRole('button', { name: 'Add catalog' }).click();
  await page.locator('dialog[open]').getByRole('button', { name: 'Add catalog' }).click();
  await expect(page.getByText(repo).first()).toBeVisible();
  for (const [theme, width] of variants) {
    const name = `newer-${theme}-${width}`;
    await page.goto(`${base}/stacks/new`);
    // An app that is not Brine's says so before it is opened, and in its form.
    await page.getByRole('button', { name: /^Notes from / }).click();
    await expect(page.getByText(/^From .*, not from Brine$/)).toBeVisible();
    await page.getByRole('button', { name: 'Name, port' }).click();
    await page.locator('#new-apps').getByLabel('Name', { exact: true }).fill(name);
    await page.locator('[data-create-submit]:visible').click();
    await page.waitForURL(`**${stackPath(name)}`);
    // The person's own edit, of the line the app changes too.
    const csrf = await page.locator('meta[name=csrf-token]').getAttribute('content');
    const saved = await page.request.put(`${base}${webStackPath(name)}`, {
      headers: { 'X-CSRF-Token': csrf },
      form: { pkl_content: recipe('notes:1-mine').replace('my-app', name) },
    });
    expect(saved.ok()).toBe(true);
  }
  publish([port, title], recipe('notes:2', 'volumes { ["data"] {} }\n'));
  await page.goto(`${base}/settings/catalogs`);
  await page.getByRole('button', { name: /^Refresh/ }).click();
  await page.waitForLoadState('networkidle');
  await page.close();
});

test.afterAll(() => fs.rmSync(repo, { recursive: true, force: true }));

for (const [theme, width] of variants) {
  test(`a newer recipe is reviewed and accepted by keyboard (${theme}, ${width}px)`, async ({ page }, info) => {
    const name = `newer-${theme}-${width}`;
    const shot = what => page.screenshot({ path: info.outputPath(`${what}.png`), fullPage: true });
    await page.setViewportSize({ width, height: 900 });
    await page.addInitScript(value => localStorage.setItem('theme', value), theme);
    await signIn(page);
    await page.goto(`${base}${stackPath(name)}`);
    const details = async () => {
      // A stack never deployed opens on Compose.
      await page.getByRole('tab', { name: 'Overview' }).press('Enter');
      await page.locator('h1 .ui-opens').press('Enter');
    };
    // It waits on the page like other things, not behind the name.
    await page.getByRole('tab', { name: 'Overview' }).press('Enter');
    const line = page.locator('#stack-recipe');
    await expect(line).toContainText('Newer recipe');
    expect(await overflow(page)).toBeLessThanOrEqual(0);
    await shot('line');
    await line.getByRole('link', { name: 'Review' }).press('Enter');

    await expect(page.getByRole('heading', { level: 1 })).toHaveText(`Newer recipe for ${name}`);
    await expect(page.getByText('not from Brine')).toBeVisible();
    const keep = page.getByRole('radio', { name: "Keep the stack's" });
    await expect(keep).not.toBeChecked();
    expect(await overflow(page)).toBeLessThanOrEqual(0);
    await shot('conflict');
    await keep.focus();
    await page.keyboard.press('ArrowDown'); // the catalog's
    await expect(page.getByRole('radio', { name: "Take the catalog's" })).toBeChecked();
    await page.getByRole('button', { name: 'Compare' }).press('Enter');

    await expect(page.locator('.ui-diff-src')).toContainText('+     image = "notes:2"');
    await expect(page.getByLabel('Title')).toHaveValue('My notes');
    await expect(page.getByLabel('Port')).toHaveCount(0);
    expect(await overflow(page)).toBeLessThanOrEqual(0);

    // An edit by hand is shown before it can be accepted.
    await page.getByRole('button', { name: 'Edit the file by hand' }).press('Enter');
    const file = page.getByLabel('The file as it will be saved');
    await file.focus();
    await file.press('ControlOrMeta+End');
    await page.keyboard.type('// by hand\n');
    await page.getByRole('button', { name: 'Accept', exact: true }).press('Enter');
    await expect(page.locator('#recipe-note')).toContainText('This is the difference with your edits');
    await expect(page.locator('.ui-diff-src')).toContainText('// by hand');
    await shot('review');

    await page.getByRole('button', { name: 'Accept', exact: true }).press('Enter');
    await page.waitForURL(`**${stackPath(name)}`);
    await details();
    await expect(page.locator('#stack-facts')).toBeVisible();
    await expect(page.locator('#stack-recipe')).toHaveCount(0);
  });
}
