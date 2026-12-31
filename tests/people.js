// Signing in to a fixture that has people, --synthetic-people.

// asOwner is a page of the owner, at next.
async function asOwner(browser, root, next = '/stacks') {
  const page = await (await browser.newContext()).newPage();
  await page.goto(`${root}/login?next=${encodeURIComponent(next)}`);
  // Where a provider is on, the password stands behind it.
  const more = page.locator('.login-more:not([open]) > summary');
  if (await more.count()) await more.click();
  await page.locator('#user').fill('admin');
  await page.locator('#password').fill('fixture-only-not-a-secret');
  await page.locator('#password').press('Enter');
  await page.waitForURL(url => url.pathname !== '/login');
  return page;
}

// asPerson is a page of name: the fixture's provider signs in whom the cookie
// names.
async function asPerson(browser, root, name) {
  const context = await browser.newContext();
  await context.addCookies([{ name: 'fixture-person', value: name, url: root }]);
  const page = await context.newPage();
  await page.goto(`${root}/login/oidc`);
  await page.waitForURL(url => url.origin === root && !url.pathname.startsWith('/login'));
  return page;
}

module.exports = { asOwner, asPerson };
