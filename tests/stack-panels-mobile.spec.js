const { test, expect } = require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');
const base=process.env.BRINE_FIXTURE_BASE_URL;
for(const width of [320,390,768,1440])test('stack sections, dates and actions fit '+width+'px', async({page})=>{
 await page.setViewportSize({width,height:844});await page.goto(base+stackPath('homepage'));
 await page.locator('h1 .ui-opens').click();
 const stamp=page.locator('#stack-facts time').first(),exact=page.locator('#stack-facts .exact-time').first();
 await expect(stamp).toHaveText(/ago|in |just now/);await stamp.focus();await expect(exact).toBeVisible();
 await expect(stamp).toHaveAttribute('title',/UTC/);await stamp.blur();await expect(exact).toBeHidden();
 const more=page.locator('.stack-more-tabs > summary');if(await more.isVisible())await more.click();
 await page.locator('[data-more-tab="Variables"]:visible, #tab-Variables:visible').first().click();await expect(page.locator('#stack-variables-content')).toBeVisible();
 expect(await page.evaluate(()=>document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
 if(width<=680)await page.getByRole('group',{name:'Stack actions'}).getByRole('button',{name:'More'}).click();
 for(const name of ['Down','Teardown'])await expect(page.getByRole('button',{name,exact:true})).toBeVisible();
});
