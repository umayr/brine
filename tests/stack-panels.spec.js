const {test,expect}=require('@playwright/test');
const base=process.env.BRINE_FIXTURE_BASE_URL;
test('stack workspace separates source, runtime and variables without hiding actions',async({page})=>{
 await page.goto(base+'/stacks/media');
 const tab=name=>page.getByRole('tab',{name,exact:true});
 await expect(tab('Overview')).toHaveAttribute('aria-selected','true');
 await expect(page.locator('#stack-containers')).toBeVisible(); await expect(page.locator('.pk-panel:visible')).toHaveCount(0);
 await page.locator('#stack-details > summary').click();
 const fact=name=>page.locator('#stack-details dt',{hasText:new RegExp('^'+name+'$')}).locator('..').locator('dd');
 await expect(fact('Source')).toContainText('Git');
 await expect(fact('Target')).toContainText('this host');
 await tab('Overview').focus(); await page.keyboard.press('ArrowRight'); await expect(tab('Compose')).toBeFocused();
 await expect(page.locator('.pk-panel:visible')).toBeVisible(); await expect(page.locator('#stack-containers')).toBeHidden();
 const git=page.getByRole('button',{name:'Git source'});
 await git.click(); await expect(page.locator('#git-source-panel')).toBeHidden();
 await git.click(); await expect(page.locator('#git-source-actions')).toBeVisible();
 await tab('Variables').click(); await expect(page.locator('#stack-variables-content')).toBeVisible();
 await expect(page.locator('#host-plan-button')).toBeVisible();
 await page.getByRole('button',{name:'Restore',exact:true}).click();
 await expect(tab('History')).toBeFocused(); await expect(page.getByText(/Source history and restore require an authenticated/)).toBeVisible();
 await page.keyboard.press('Home'); await expect(tab('Overview')).toBeFocused();
 await expect(page.locator('#stack-containers')).toBeVisible();
});
test('a History deep link loads its evidence after navigation or reload',async({page})=>{
 let count=0;
 await page.route('**/web/stacks/media/history',route=>route.fulfill({contentType:'text/html',body:'<p>History read '+(++count)+'</p>'}));
 await page.goto(base+'/stacks/media?tab=history');
 await expect(page.getByRole('tab',{name:'History'})).toHaveAttribute('aria-selected','true');
 await expect(page.locator('#stack-history-content')).toHaveText('History read 1');
 await page.reload();await expect(page.locator('#stack-history-content')).toHaveText('History read 2');
});
test('Plan preserves the response while browsing and closing returns to the Overview',async({page})=>{
 await page.route('**/web/stacks/media/host/plan',route=>route.fulfill({contentType:'text/html',body:'<p>Synthetic result</p>'}));
 await page.goto(base+'/stacks/media');await page.locator('#host-plan-button').click();
 const tab=page.getByRole('tab',{name:'Plan',exact:true});
 await expect(tab).toBeFocused();await expect(page.locator('#plan-result')).toHaveText('Synthetic result');
 await page.getByRole('tab',{name:'Compose'}).click();await tab.click();
 await expect(page.locator('#plan-result')).toHaveText('Synthetic result');await page.getByRole('button',{name:'Close plan'}).click();
 await expect(tab).toBeHidden();await expect(page.getByRole('tab',{name:'Overview'})).toBeFocused();
});

// The fixture runs without sign-in, as --no-auth does.
test('without a signed-in owner the stack page asks for nothing it would be refused', async ({ page }) => {
  const refused = [];
  page.on('response', r => { if (r.status() >= 400) refused.push(`${r.status()} ${new URL(r.url()).pathname}`); });
  await page.goto(`${base}/stacks/homepage?tab=history`);
  await expect(page.locator('#stack-history-owner')).toBeVisible();
  await page.waitForLoadState('networkidle');
  expect(refused).toEqual([]);
  await expect(page.locator('#toasts')).toBeEmpty();
});
