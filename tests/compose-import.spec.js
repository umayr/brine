const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');

// The fixture that stores the stacks it is asked to create.
const base = process.env.BRINE_RECIPES_BASE_URL;

const compose = `services:
  web:
    image: ghcr.io/example/shop:\${SHOP_VERSION:-1.4}
    ports: ["8080:80"]
    environment:
      API_TOKEN: \${API_TOKEN}
    volumes:
      - /srv/shop/uploads:/uploads
      - ./config:/config
    depends_on:
      db: {condition: service_healthy}
  db:
    image: postgres:16
    environment:
      POSTGRES_PASSWORD: synthetic-password
    volumes:
      - dbdata:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD", "pg_isready"]
    profiles: [data]
volumes:
  dbdata:
`;
const refused = compose.replace('/srv/shop/uploads', '~shop/uploads');

for (const [label, width, running] of [['a new stack', 1280, false], ['a stack Compose runs', 320, true]]) {
  test(`a stack is created from a Compose file: ${label}`, async ({ page }) => {
    await page.setViewportSize({ width, height: 850 });
    const fits = () => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth);
    const name = running ? 'compose-moved' : 'compose-new';
    let creations = 0;
    page.on('request', r => { if (r.method() === 'POST' && new URL(r.url()).pathname === '/web/stacks') creations++; });

    await page.goto(new URL('/stacks/new', base).href);
    await page.getByRole('button', { name: 'Paste Compose' }).click();
    const form = page.locator('#compose-source');
    const result = page.locator('#compose-result');
    await form.getByLabel('Name', { exact: true }).fill(name);
    const file = form.getByRole('textbox', { name: 'Compose file' });
    if (running) {
      await page.getByLabel('Or choose a file').setInputFiles({ name: 'compose.yaml', mimeType: 'text/yaml', buffer: Buffer.from(refused) });
      await expect(file).toHaveValue(refused);
    } else {
      await file.fill(refused);
    }

    const folder = form.getByRole('textbox', { name: 'Compose folder on the host' });
    // The choice is made with the keyboard; the project is asked only if it runs.
    const project = form.getByRole('textbox', { name: 'Project name' });
    await expect(project).toBeHidden();
    await form.getByRole('radio', { name: 'No, it is new' }).focus();
    await page.keyboard.press('Space');
    if (running) {
      await page.keyboard.press('ArrowDown');
      await expect(form.getByRole('radio', { name: 'Yes, under Compose or Portainer' })).toBeChecked();
      await project.fill('oldshop');
      await folder.fill('/srv/oldshop');
    } else {
      await expect(project).toBeHidden();
      await expect(folder).toBeHidden();
    }

    const convert = form.getByRole('button', { name: 'Convert' });
    await convert.press('Enter');
    await expect(result.getByRole('alert')).toContainText('1 problem in the Compose file');
    await expect(result.getByRole('alert')).toContainText('Line 8 · service web · volumes');
    await expect(result.getByRole('alert')).toContainText('home folder of a named user');
    await expect(file).toHaveValue(refused);
    expect(await fits()).toBe(true);

    await file.fill(compose);
    await expect(result).toBeEmpty();
    await convert.click();
    const notes = result.getByRole('status').filter({ hasText: 'Check before you create' });
    // Create is beside the heading, and ready.
    await expect(notes.getByRole('button', { name: 'Create' })).toBeFocused();
    // Shown at once: only what has to be acted on.
    const act = notes.locator('[data-compose-act]');
    await expect(act).toContainText('db · POSTGRES_PASSWORD (line 15)');
    await expect(act).toContainText('API_TOKEN');
    await expect(act).not.toContainText('SHOP_VERSION');
    await expect(act.locator('li')).toHaveCount(3);
    await expect(act.getByRole('link', { name: 'Move it to a secret' })).toHaveAttribute('href', /docs\/secrets\.md$/);
    await expect(notes).not.toContainText('synthetic-password');
    // The rest opens behind one line, by keyboard or click.
    const more = notes.locator('[aria-controls="compose-notes"]');
    const rest = notes.locator('#compose-notes');
    await expect(more).toHaveText(/^\d+ notes on the conversion$/);
    await expect(rest).toBeHidden();
    if (running) await more.click();
    else await more.press('Enter');
    await expect(rest).toBeVisible();
    await expect(rest).toContainText('SHOP_VERSION');
    await expect(rest.locator('.nf-compose-file').filter({ hasText: /^db$/ })).toHaveCount(1);
    await expect(rest).toContainText('profiles on line 20 is left out');
    if (running) {
      await expect(act).toContainText('Compose still runs this app');
      await expect(rest).toContainText('with the data as it is: oldshop_dbdata');
      await expect(rest).toContainText('written as /srv/oldshop/config');
    } else {
      await expect(act).toContainText('./config');
      await expect(rest).toContainText('Volumes are new and empty');
      await expect(rest).toContainText(`<deploy-dir>${stackPath(name)} on a paired host`);
    }
    expect(await fits()).toBe(true);
    const editor = result.getByRole('textbox', { name: 'Contents of compose.pkl' });
    await expect(editor).toBeVisible();
    await expect(editor).toContainText(`name = "${name}"`);
    await expect(editor).toContainText('import "dill:helpers" as dill');
    await expect(editor).toContainText('restart = "no"');
    expect(await fits()).toBe(true);
    expect(creations).toBe(0);

    // What is changed in the editor is what is saved.
    await editor.press('ControlOrMeta+Home');
    await editor.press('Enter');
    await editor.press('ControlOrMeta+Home');
    await page.keyboard.type('// Reviewed in the browser');
    await result.locator('[data-create-submit]').click();
    await expect(page).toHaveURL(new RegExp(`${stackPath(name)}\\?${running ? 'compose=oldshop&' : ''}secret=api-token&var=API_TOKEN&var=SHOP_VERSION$`));
    await expect(page.locator('#stack-source')).toContainText('// Reviewed in the browser');
    await expect(page.getByRole('status').filter({ hasText: 'reads these variables' })).toContainText('API_TOKEN, SHOP_VERSION');
    const next = page.getByRole('status').filter({ hasText: 'Next: move from Compose' });
    if (running) {
      await expect(next).toContainText('project oldshop');
      await expect(next).toContainText('Keep the volumes');
    } else {
      await expect(next).toHaveCount(0);
    }
    expect(await fits()).toBe(true);
    expect(creations).toBe(1);
  });
}

const withEnv = `services:
  web:
    image: ghcr.io/example/app:\${APP_TAG}
    env_file:
      - .env
      - {path: mail.env, required: false}
`;

for (const [label, width, theme] of [['wide', 1280, 'light'], ['narrow, dark', 320, 'dark']]) {
  test(`the env files of a Compose file become the stack's variables: ${label}`, async ({ page }) => {
    await page.setViewportSize({ width, height: 850 });
    await page.emulateMedia({ colorScheme: theme });
    const fits = () => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth);
    const name = `compose-env-${width}`;
    await page.goto(new URL('/stacks/new', base).href);
    await page.getByRole('button', { name: 'Paste Compose' }).click();
    const form = page.locator('#compose-source');
    const result = page.locator('#compose-result');
    await form.getByLabel('Name', { exact: true }).fill(name);
    await form.getByRole('textbox', { name: 'Compose file' }).fill(withEnv);
    await form.getByRole('radio', { name: 'No, it is new' }).check();
    const convert = form.getByRole('button', { name: 'Convert' });
    await convert.click();

    const env = form.getByRole('textbox', { name: 'Contents of .env' });
    const mail = form.getByRole('textbox', { name: /Contents of mail\.env/ });
    await expect(env).toBeVisible();
    await expect(mail).toBeVisible();
    await expect(form).toContainText('not a secret');
    await expect(form).toContainText('unencrypted');
    await form.getByRole('button', { name: 'Not for passwords' }).press('Enter');
    await expect(form.getByRole('link', { name: 'secrets', exact: true })).toHaveAttribute('href', '/settings/secrets');
    await expect(result.getByRole('textbox')).toHaveCount(0);

    await env.fill('APP_TAG=3\nDB_PASSWORD=$synthetic-env-value\n');
    await convert.click();
    await expect(result.getByRole('alert')).toContainText('env file .env · Line 2');
    await expect(result).not.toContainText('synthetic-env-value');
    // What was pasted stays.
    await expect(env).toHaveValue(/synthetic-env-value/);

    await page.getByLabel('Or choose it for .env').setInputFiles({ name: '.env', mimeType: 'text/plain', buffer: Buffer.from("APP_TAG=3\r\nDB_PASSWORD='synthetic-env-value'\r\n") });
    await expect(env).toHaveValue(/'synthetic-env-value'/);
    await expect(result).toBeEmpty();
    await convert.click();
    const notes = result.getByRole('status').filter({ hasText: 'Check before you create' });
    await notes.locator('[aria-controls="compose-notes"]').click();
    await expect(notes.locator('#compose-notes')).toContainText('APP_TAG, DB_PASSWORD');
    await expect(result).not.toContainText('synthetic-env-value');
    await expect(env).toHaveCount(1);
    expect(await fits()).toBe(true);

    await result.locator('[data-create-submit]').click();
    // The fixture's agent says every stack grants a secret, which this one lacks.
    await expect(page).toHaveURL(new RegExp(`${stackPath(name)}\\?secret=api-token$`));
    expect(page.url()).not.toContain('synthetic');
    await page.goto(new URL(`${stackPath(name)}#variables`, base).href);
    const more = page.locator('.stack-more-tabs > summary');
    if (await more.isVisible()) await more.click();
    await page.locator('[data-more-tab="Variables"]:visible, #tab-Variables:visible').first().click();
    await expect(page.locator('input[value="synthetic-env-value"]')).toBeVisible();
  });
}

const quadlet = [
  { name: 'db.container', text: '[Container]\nImage=postgres:16\nVolume=db.volume:/var/lib/postgresql/data\nEnvironment=POSTGRES_PASSWORD=synthetic-password\n' },
  { name: 'db.volume', text: '[Volume]\n' },
];

for (const [label, width, theme, how] of [['chosen, wide', 1280, 'light', 'chosen'], ['dropped, narrow, dark', 390, 'dark', 'dropped']]) {
  test(`a stack is created from Quadlet files that systemd runs: ${label}`, async ({ page }) => {
    await page.setViewportSize({ width, height: 850 });
    await page.emulateMedia({ colorScheme: theme });
    const fits = () => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth);
    const name = `quadlet-${how}`;
    await page.goto(new URL('/stacks/new', base).href);
    await page.getByRole('button', { name: 'Paste Compose' }).click();
    const form = page.locator('#compose-source');
    const result = page.locator('#compose-result');
    await form.getByLabel('Name', { exact: true }).fill(name);
    const folder = form.locator('#compose-quadlet-folder');
    await expect(folder).toBeHidden();

    if (how === 'chosen') {
      await page.locator('#compose-file').setInputFiles(quadlet.map(f => ({ name: f.name, mimeType: 'text/plain', buffer: Buffer.from(f.text) })));
    } else {
      const transfer = await page.evaluateHandle(files => {
        const out = new DataTransfer();
        for (const f of files) out.items.add(new File([f.text], f.name));
        return out;
      }, quadlet);
      await page.locator('#compose-text').dispatchEvent('drop', { dataTransfer: transfer });
    }
    await expect(page.locator('#compose-text')).toHaveValue(/# db\.container\n[^]*# db\.volume\n/);
    // The text says it is Quadlet, and the form asks what that needs.
    await expect(form.locator('label[for="compose-text"]')).toHaveText('Quadlet files');
    await form.locator('#compose-running-no').focus();
    await page.keyboard.press('Space');
    await page.keyboard.press('ArrowDown');
    await expect(form.locator('#compose-running-yes')).toBeChecked();
    await expect(form).toContainText('Yes, under systemd');
    await expect(form.locator('#compose-project')).toBeHidden();
    await folder.fill('/etc/containers/systemd');
    expect(await fits()).toBe(true);

    await form.getByRole('button', { name: 'Convert' }).press('Enter');
    const notes = result.getByRole('status').filter({ hasText: 'Check before you create' });
    await expect(notes.locator('[data-compose-act]')).toContainText('systemd still runs these containers');
    await notes.locator('[aria-controls="compose-notes"]').press('Enter');
    await expect(notes.locator('#compose-notes')).toContainText('systemd-db');
    await expect(notes).not.toContainText('synthetic-password');
    expect(await fits()).toBe(true);

    await result.locator('[data-create-submit]').click();
    await expect(page).toHaveURL(new RegExp(`${stackPath(name)}\\?`));
    expect(page.url()).not.toContain('synthetic');
    const next = page.getByRole('status').filter({ hasText: 'Next: move from Quadlet' });
    await expect(next).toContainText('sudo systemctl stop db.service');
    await expect(next).toContainText('/etc/containers/systemd/db.container');
    expect(await fits()).toBe(true);
  });
}
