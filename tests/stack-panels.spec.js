const {test,expect}=require('@playwright/test');
const { stackPath, webStackPath } = require('./helpers/stack.cjs');
const base=process.env.BRINE_FIXTURE_BASE_URL;
test('stack workspace separates source, runtime and variables without hiding actions',async({page})=>{
 await page.goto(base+stackPath('media'));
 const tab=name=>page.getByRole('tab',{name,exact:true});
 await expect(tab('Overview')).toHaveAttribute('aria-selected','true');
 await expect(page.locator('#stack-containers')).toBeVisible(); await expect(page.locator('.pk-panel:visible')).toHaveCount(0);
 await page.locator('h1 .ui-opens').click();
 const fact=name=>page.locator('#stack-facts dt',{hasText:new RegExp('^'+name+'$')}).locator('..').locator('dd');
 await expect(fact('Source')).toContainText('Git');
 await expect(fact('Target')).toContainText('this host');
 await tab('Overview').focus(); await page.keyboard.press('ArrowRight'); await expect(tab('Compose')).toBeFocused();
 await expect(page.locator('.pk-panel:visible')).toBeVisible(); await expect(page.locator('#stack-containers')).toBeHidden();
 await expect(page.locator('.pk-panel:visible .tok-keyword').first()).toHaveText('amends');
 const git=page.getByRole('button',{name:'Git source'});
 await git.click(); await expect(page.locator('#git-source-panel')).toBeHidden();
 await git.click(); await expect(page.locator('#git-source-actions')).toBeVisible();
 await tab('Variables').click(); await expect(page.locator('#stack-variables-content')).toBeVisible();
 await expect(page.locator('#host-plan-button')).toBeVisible();
 await tab('History').click(); await expect(page.locator('#panel-History')).toBeVisible();
 await page.keyboard.press('Home'); await expect(tab('Overview')).toBeFocused();
 await expect(page.locator('#stack-containers')).toBeVisible();
});
test('Plan preserves the response while browsing and closing returns to where it was asked for',async({page})=>{
 await page.route(`**${webStackPath('media')}/host/plan`,route=>route.fulfill({contentType:'text/html',body:'<p>Synthetic result</p>'}));
 await page.goto(base+stackPath('media'));await page.locator('#host-plan-button').click();
 const tab=page.getByRole('tab',{name:'Plan',exact:true});
 const close=page.locator('#plan-result').getByRole('button',{name:'Close',exact:true});
 await expect(close).toBeFocused();await expect(page.locator('#plan-result')).toContainText('Synthetic result');
 await page.getByRole('tab',{name:'Compose'}).click();await tab.click();
 await expect(page.locator('#plan-result')).toContainText('Synthetic result');await close.click();
 await expect(tab).toBeHidden();await expect(page.locator('#panel-Overview')).toBeVisible();await expect(page.locator('#host-plan-button')).toBeFocused();
});

// The fixture runs without sign-in, as --no-auth does.
test('without a signed-in owner the stack page asks for nothing it would be refused', async ({ page }) => {
  const refused = [];
  page.on('response', r => { if (r.status() >= 400) refused.push(`${r.status()} ${new URL(r.url()).pathname}`); });
  await page.goto(`${base}${stackPath('homepage')}?tab=history`);
  await expect(page.locator('#stack-history-owner')).toBeVisible();
  await page.waitForLoadState('networkidle');
  expect(refused).toEqual([]);
  await expect(page.locator('#toasts')).toBeEmpty();
});
