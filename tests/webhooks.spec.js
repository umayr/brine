const { test, expect } = require('@playwright/test');
const root = process.env.BRINE_WEBHOOK_FIXTURE_BASE_URL;
test.skip(!root, 'Requires the disposable authenticated webhook fixture');

test('Webhooks manages real persisted configuration without executing or fabricating deliveries', async ({ browser }) => {
 const context = await browser.newContext({viewport:{width:1440,height:1000}}), page = await context.newPage(), errors=[];
 page.on('pageerror',e=>errors.push(e.message));
 await page.goto(root+'/login?next=%2Fsettings%2Fwebhooks');
 await page.getByLabel('Username',{exact:true}).fill('admin');await page.getByLabel('Password',{exact:true}).fill('fixture-only-not-a-secret');await page.getByRole('button',{name:'Sign in',exact:true}).click();
 await page.waitForURL('**/settings/webhooks');await expect(page.getByRole('heading',{name:'Your next connection starts here'})).toBeVisible();
 await page.getByRole('button',{name:'+ Add endpoint',exact:true}).click();
 await page.getByLabel('Name',{exact:true}).fill('Browser receiver');await page.getByLabel('Destination URL',{exact:true}).fill('https://hooks.example.test/brine');
 await page.getByRole('button',{name:'Save endpoint',exact:true}).click();await expect(page.getByRole('alert')).toContainText('Select at least one event');
 await page.getByRole('checkbox',{name:'operation.completed',exact:true}).check();
 let releaseInventory, sawInventory;const inventoryHeld=new Promise(resolve=>releaseInventory=resolve), inventoryStarted=new Promise(resolve=>sawInventory=resolve);let creates=0;page.on('request',r=>{if(r.method()==='POST'&&r.url()===root+'/api/webhooks/endpoints')creates++;});
 await page.route('**/api/webhooks/',async route=>{sawInventory();await inventoryHeld;await route.continue();});
 await page.getByRole('button',{name:'Save endpoint',exact:true}).click();await inventoryStarted;await expect(page.getByRole('button',{name:'Save endpoint',exact:true})).toBeDisabled();await expect(page.getByLabel('Name',{exact:true})).toBeDisabled();await expect(page.getByLabel('Destination URL',{exact:true})).toBeDisabled();await page.locator('#hooks-form').evaluate(f=>f.requestSubmit());expect(creates).toBe(1);releaseInventory();
 const dialog=page.getByRole('dialog');await expect(dialog.getByRole('heading',{name:'Save this signing secret'})).toBeVisible();await page.unroute('**/api/webhooks/');const secret=await dialog.getByLabel('Signing secret',{exact:true}).inputValue();expect(secret).toMatch(/^[a-f0-9]{64}$/);await dialog.getByRole('button',{name:'Reveal',exact:true}).click();await expect(dialog.getByLabel('Signing secret',{exact:true})).toHaveAttribute('type','text');await dialog.getByRole('button',{name:'Done',exact:true}).click();expect((await page.content()).includes(secret)).toBe(false);
 await expect(page.getByRole('row',{name:/^Browser receiver/})).toBeVisible();
 const csrf=await page.locator('meta[name=csrf-token]').getAttribute('content');
 expect((await context.request.post(root+'/api/webhooks/endpoints',{data:{name:'No CSRF'}})).status()).toBe(403);
 const inventory=await context.request.get(root+'/api/webhooks/');expect(inventory.status()).toBe(200);expect((await inventory.text()).includes(secret)).toBe(false);
 await page.getByRole('button',{name:'Send test',exact:true}).click();await dialog.getByRole('button',{name:'Confirm',exact:true}).click();
 await expect(page.getByRole('heading',{name:'Delivery history',exact:true})).toBeVisible();await page.getByRole('button',{name:'webhook.test',exact:true}).click();await expect(dialog).toContainText('No attempts yet');await expect(dialog).toContainText('pending');await page.getByRole('button',{name:'Close dialog',exact:true}).click();
 // A late failed details request must not replace a newly issued signing key.
 let finishOldDetails;const oldDetailsReady=new Promise(resolve=>{finishOldDetails=resolve;});let oldRoute;await page.route('**/api/webhooks/deliveries/*/attempts',route=>{oldRoute=route;finishOldDetails();});await page.getByRole('button',{name:'webhook.test',exact:true}).click();await oldDetailsReady;await page.getByRole('button',{name:'Close dialog',exact:true}).click();await page.locator('#hooks-tabs').getByRole('link',{name:'Outgoing notifications',exact:true}).click();await page.getByRole('button',{name:'Rotate secret',exact:true}).click();await dialog.getByRole('button',{name:'Confirm',exact:true}).click();await expect(dialog.getByRole('heading',{name:'Save this signing secret'})).toBeVisible();await oldRoute.fulfill({status:503,contentType:'application/json',body:'{"error":"Old attempt history unavailable"}'});await expect(dialog.getByRole('heading',{name:'Save this signing secret'})).toBeVisible();await dialog.getByRole('button',{name:'Done',exact:true}).click();await page.unroute('**/api/webhooks/deliveries/*/attempts');
 await page.locator('#hooks-tabs').getByRole('link',{name:'Incoming triggers',exact:true}).click();await page.getByRole('button',{name:'+ Create trigger',exact:true}).click();await page.getByLabel('Name',{exact:true}).fill('Browser pipeline');await page.getByLabel('Allowed action',{exact:true}).selectOption('plan');await page.getByRole('button',{name:'Review trigger',exact:true}).click();await expect(dialog).toContainText('homepage');await expect(dialog).toContainText('Local (synthetic)');await dialog.getByRole('button',{name:'Confirm',exact:true}).click();await expect(dialog.getByRole('heading',{name:'Save this signing secret'})).toBeVisible();await dialog.getByRole('button',{name:'Done',exact:true}).click();await expect(page.getByRole('row',{name:/^Browser pipeline/})).toBeVisible();
 await page.getByRole('button',{name:'+ Create trigger',exact:true}).click();
 await page.getByLabel('Name',{exact:true}).fill('Daily fixture plan');await page.getByLabel('Local time',{exact:true}).fill('03:45');await page.getByLabel('Time zone',{exact:true}).fill('Asia/Kathmandu');await page.getByRole('button',{name:'Review trigger',exact:true}).click();await expect(dialog).toContainText('03:45 (Asia/Kathmandu)');await dialog.getByRole('button',{name:'Confirm',exact:true}).click();
 const scheduled=page.getByRole('row').filter({hasText:'Daily fixture plan'});await expect(scheduled).toContainText('Daily 03:45 · Asia/Kathmandu');await expect(scheduled.getByRole('button',{name:'Rotate secret'})).toHaveCount(0);await scheduled.getByRole('button',{name:'Delete',exact:true}).click();await dialog.getByRole('button',{name:'Confirm',exact:true}).click();await expect(scheduled).toHaveCount(0);
 // Delayed real rotations must not disclose a key into a different view,
 // a newer dialog, or a page restored after pagehide.
 for(const boundary of ['navigation','dialog','pagehide','draft']){
  await page.goto(root+'/settings/webhooks#outgoing');await page.getByRole('button',{name:'Refresh',exact:true}).click();await expect(page.locator('#hooks-view')).toHaveAttribute('aria-busy','false');await expect(page.getByRole('row',{name:/^Browser receiver/})).toBeVisible();
  let held, response, signingKey, started;const ready=new Promise(resolve=>started=resolve);
  await page.route('**/api/webhooks/endpoints/*/rotate',async route=>{response=await route.fetch();expect(response.status()).toBe(200);signingKey=(await response.json()).secret;held=route;started();});
  await page.getByRole('button',{name:'Rotate secret',exact:true}).click();await dialog.getByRole('button',{name:'Confirm',exact:true}).click();await ready;
  if(boundary==='navigation')await page.locator('#hooks-tabs').getByRole('link',{name:'Event catalog',exact:true}).click();
  if(boundary==='draft'){await page.getByRole('button',{name:'+ Add endpoint',exact:true}).click();await page.getByLabel('Name',{exact:true}).fill('Preserve this newer draft');await expect(page.getByRole('button',{name:'Save endpoint',exact:true})).toBeDisabled();await expect(page.locator('#hooks-form-error')).toContainText('Your draft is retained');await page.locator('#hooks-form').evaluate(f=>f.dispatchEvent(new Event('submit',{bubbles:true,cancelable:true})));await expect(page.locator('#hooks-status')).toContainText('Another configuration save is pending');}
  if(boundary==='dialog'){await page.locator('[data-hook=time]').first().click();await expect(dialog.getByRole('heading',{name:'Exact timestamp'})).toBeVisible();}
  if(boundary==='pagehide')await page.evaluate(()=>{window.dispatchEvent(new PageTransitionEvent('pagehide'));window.dispatchEvent(new PageTransitionEvent('pageshow'));});
  await held.fulfill({response});await expect(page.locator('#hooks-status')).toContainText('late signing key');await expect(page.locator('#hooks-secret')).toHaveCount(0);expect((await page.content()).includes(signingKey)).toBe(false);
  if(boundary==='draft'){await expect(page.getByLabel('Name',{exact:true})).toHaveValue('Preserve this newer draft');await expect(page.getByRole('button',{name:'Save endpoint',exact:true})).toBeEnabled();}
  if(boundary==='dialog')await expect(dialog.getByRole('heading',{name:'Exact timestamp'})).toBeVisible();
  await page.unroute('**/api/webhooks/endpoints/*/rotate');if(await dialog.isVisible())await page.getByRole('button',{name:'Close dialog',exact:true}).click();
 }
 await page.goto(root+'/settings/webhooks#incoming');await page.getByRole('link',{name:'View all unresolved requests',exact:true}).click();await expect(page.getByRole('heading',{name:'Unresolved requests',exact:true})).toBeVisible();await expect(page.getByRole('heading',{name:'No unresolved requests',exact:true})).toBeVisible();
 // UI contract check for cursor navigation and retired-trigger inspection.
 // Database retention and >200 real records are independently tested in Go.
 const retired={id:'req_old_retired',trigger_id:'trg_retired',idempotency_key:'old-blocker',status:'unknown',outcome:'unknown',updated_at:'2026-01-01T00:00:00Z',binding:{stack_id:'retained-stack',target_id:'retained-target',action:'stop'}};
 await page.route('**/api/webhooks/requests?**',async route=>{const cursor=new URL(route.request().url()).searchParams.get('cursor');await route.fulfill({json:{can_manage:true,requests:[cursor?{...retired,id:'req_old_second',idempotency_key:'second-blocker'}:retired],next_cursor:cursor?'':'req_old_retired'}});});
 await page.goto(root+'/settings/webhooks#incoming');await page.getByRole('link',{name:'View all unresolved requests',exact:true}).click();await expect(page.locator('#hooks-view')).toContainText('old-blocker');await expect(page.locator('#hooks-view')).toContainText('Retired trigger');await page.getByRole('link',{name:'Next unresolved requests',exact:true}).click();await expect(page.locator('#hooks-view')).toContainText('second-blocker');await page.getByRole('button',{name:'Review inspection',exact:true}).click();await expect(dialog).toContainText('retained-stack');await expect(dialog).toContainText('retained-target');await expect(dialog).toContainText('req_old_second');await page.getByRole('button',{name:'Close dialog',exact:true}).click();await page.unroute('**/api/webhooks/requests?**');
 // Recovery reads must work on a fresh document even when aggregate inventory is broken.
 await page.goto(root+'/settings/webhooks#outgoing');await expect(page.getByRole('row',{name:/^Browser receiver/})).toBeVisible();
 await page.route('**/api/webhooks/',route=>route.fulfill({status:503,json:{error:'Unrelated deliveries unavailable'}}));
 const cachedInventory=await (await context.request.get(root+'/api/webhooks/')).json();const cachedTrigger=cachedInventory.triggers[0];
 await page.route('**/api/webhooks/requests?**',route=>route.fulfill({json:{requests:[retired,{...retired,id:'req_matching_cached',trigger_id:cachedTrigger.id,idempotency_key:'matching-cached'}],next_cursor:'',can_manage:true}}));
 await page.getByRole('button',{name:'Refresh',exact:true}).click();await expect(page.getByRole('heading',{name:'Webhook configuration unavailable'})).toBeVisible();await page.getByRole('link',{name:'View unresolved requests independently'}).click();await expect(page.locator('#hooks-view')).toContainText('Trigger label unavailable');await expect(page.locator('#hooks-view')).not.toContainText(cachedTrigger.name);await expect(page.getByRole('row').filter({hasText:'matching-cached'})).toContainText('Trigger label unavailable');await expect(page.getByRole('row').filter({hasText:'old-blocker'})).toContainText('Trigger label unavailable');
 await page.goto(root+'/settings/webhooks?recovery=1#unresolved');await expect(page.locator('#hooks-view')).toContainText('old-blocker');await expect(page.locator('#hooks-view')).toContainText('Trigger label unavailable');await page.getByRole('button',{name:'Review inspection',exact:true}).first().click();await expect(dialog).toContainText('retained-target');await page.getByRole('button',{name:'Close dialog',exact:true}).click();await page.unroute('**/api/webhooks/requests?**');await page.unroute('**/api/webhooks/');
 // Missing original bindings/actions must not silently become a different grant.
 const currentTriggers=await (await context.request.get(root+'/api/webhooks/')).json(),existingTrigger=currentTriggers.triggers[0];
 for(const missing of ['binding','action']){
  await page.route('**/api/webhooks/',async route=>{const response=await route.fetch(),body=await response.json();body.options_partial=true;body.triggers.find(t=>t.id===existingTrigger.id)[missing==='binding'?'target_id':'action']=missing==='binding'?'unavailable-old-target':'missing-action';await route.fulfill({response,json:body});});
  await page.goto(root+'/settings/webhooks#trigger/'+existingTrigger.id);await page.getByRole('button',{name:'Refresh',exact:true}).click();await expect(page.locator('#hooks-view')).toHaveAttribute('aria-busy','false');
  await expect(page.getByLabel(missing==='binding'?'Stack / execution target':'Allowed action',{exact:true})).toHaveValue('');
  if(missing==='binding')await page.getByLabel('Allowed action',{exact:true}).evaluate(s=>{s.add(new Option('plan','plan'));s.value='plan';});
  await page.locator('#hooks-form').evaluate(f=>f.dispatchEvent(new Event('submit',{bubbles:true,cancelable:true})));await expect(dialog).not.toBeVisible();
  if(missing==='binding')await page.getByLabel('Stack / execution target',{exact:true}).selectOption('0');
  await page.getByLabel('Allowed action',{exact:true}).selectOption('plan');await page.getByRole('button',{name:'Review trigger',exact:true}).click();await expect(dialog.getByRole('heading',{name:'Review trigger permission'})).toBeVisible();await page.getByRole('button',{name:'Close dialog',exact:true}).click();await page.unroute('**/api/webhooks/');
 }
 // Navigation during an inventory reload must also preserve a newer editor.
 await page.goto(root+'/settings/webhooks#outgoing');let readRoute,readResponse,readStarted;const reading=new Promise(resolve=>readStarted=resolve);
 await page.route('**/api/webhooks/',async route=>{readResponse=await route.fetch();readRoute=route;readStarted();});
 await page.getByRole('button',{name:'Rotate secret',exact:true}).click();await dialog.getByRole('button',{name:'Confirm',exact:true}).click();await reading;
 await page.getByRole('button',{name:'+ Add endpoint',exact:true}).click();await page.getByLabel('Name',{exact:true}).fill('Draft during inventory reload');await readRoute.fulfill({response:readResponse});await expect(page.locator('#hooks-status')).toContainText('late signing key');await expect(page.getByLabel('Name',{exact:true})).toHaveValue('Draft during inventory reload');await expect(page.locator('#hooks-secret')).toHaveCount(0);await page.unroute('**/api/webhooks/');
 // A persisted pageshow restarts an unresolved read invalidated by pagehide.
 await page.goto(root+'/settings/webhooks#incoming');let firstRead,firstResponse,firstStarted;const interrupted=new Promise(resolve=>firstStarted=resolve);let recoveryReads=0;
 await page.route('**/api/webhooks/requests?**',async route=>{recoveryReads++;if(recoveryReads===1){firstResponse=await route.fetch();firstRead=route;firstStarted();}else await route.continue();});
 await page.getByRole('link',{name:'View all unresolved requests',exact:true}).click();await interrupted;await page.evaluate(()=>{window.dispatchEvent(new PageTransitionEvent('pagehide',{persisted:true}));window.dispatchEvent(new PageTransitionEvent('pageshow',{persisted:true}));});await expect(page.getByRole('heading',{name:'No unresolved requests',exact:true})).toBeVisible();await firstRead.fulfill({response:firstResponse});await expect(page.locator('#hooks-view')).toHaveAttribute('aria-busy','false');expect(recoveryReads).toBe(2);await page.unroute('**/api/webhooks/requests?**');
 // Preserve verified choices while visibly distinguishing missing remote probes.
 await page.route('**/api/webhooks/',async route=>{const response=await route.fetch(),body=await response.json();body.options_partial=true;await route.fulfill({response,json:body});});
 await page.goto(root+'/settings/webhooks#trigger');await page.getByRole('button',{name:'Refresh',exact:true}).click();await expect(page.locator('#hooks-view')).toContainText('Some target choices are unavailable');await expect(page.getByLabel('Stack / execution target',{exact:true})).toBeEnabled();await expect(page.getByLabel('Allowed action',{exact:true})).toHaveValue('plan');await page.unroute('**/api/webhooks/');
 for(const theme of ['light','dark'])for(const width of [1440,390]){await page.evaluate(t=>window.setBrineTheme(t),theme);await page.setViewportSize({width,height:1000});for(const section of ['outgoing','incoming','deliveries','catalog']){await page.goto(root+'/settings/webhooks#'+section);await expect(page.locator('#hooks-view')).toHaveAttribute('aria-busy','false');await page.evaluate(t=>window.setBrineTheme(t),theme);await expect(page.locator('html')).toHaveAttribute('data-theme',theme);expect(await page.evaluate(()=>document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);await page.screenshot({path:test.info().outputPath(`webhooks-${section}-${theme}-${width}.png`),fullPage:true});}}
 await page.goto(root+'/settings/webhooks#outgoing');await page.getByRole('button',{name:'Refresh',exact:true}).click();await expect(page.locator('#hooks-view')).toHaveAttribute('aria-busy','false');await expect(page.getByRole('row',{name:/^Browser receiver/})).toBeVisible();await page.getByRole('button',{name:'Pause',exact:true}).click();await expect(page.getByRole('button',{name:'Enable',exact:true})).toBeVisible();
 // Verify unavailable is not empty through a failing read, not fake success.
 await page.route('**/api/webhooks/',r=>r.fulfill({status:503,contentType:'application/json',body:'{"error":"Fixture read unavailable"}'}));await page.getByRole('button',{name:'Refresh',exact:true}).click();await expect(page.getByRole('heading',{name:'Webhook configuration unavailable'})).toBeVisible();
 expect(errors).toEqual([]);expect(csrf).toBeTruthy();await context.close();
});

test('a trigger bound to an old HTTPS target is shown disabled with the reason, and only Delete is offered', async ({ browser }) => {
 const context = await browser.newContext({viewport:{width:1440,height:1000}}), page = await context.newPage(), errors=[];
 page.on('pageerror',e=>errors.push(e.message));
 await page.goto(root+'/login?next=%2Fsettings%2Fwebhooks');
 await page.getByLabel('Username',{exact:true}).fill('admin');await page.getByLabel('Password',{exact:true}).fill('fixture-only-not-a-secret');await page.getByRole('button',{name:'Sign in',exact:true}).click();
 await page.waitForURL('**/settings/webhooks');
 const retired={id:'trg_old_https',name:'Old edge deploy',stack_id:'fixture-homepage',target_id:'remote_'+'a'.repeat(64),action:'deploy',enabled:true,requests_per_minute:60,expires_at:'2027-06-01T00:00:00Z'};
 // Its stack has no current choice, so the server names it from local inventory.
 const unlisted={...retired,id:'trg_old_unlisted',name:'Old bound deploy',stack_id:'stk_bound'};
 await page.route('**/api/webhooks/',async route=>{const response=await route.fetch(),body=await response.json();body.triggers=[...body.triggers,retired,unlisted];body.stack_names={...body.stack_names,stk_bound:'edge-app'};await route.fulfill({response,json:body});});
 await page.goto(root+'/settings/webhooks#incoming');await page.reload();
 const row=page.getByRole('row',{name:/^Old edge deploy/});
 await expect(row).toContainText('homepage → old HTTPS target');
 await expect(row).toContainText('disabled');
 await expect(row).toContainText('HTTPS targets were removed: re-pair the host with the new agent');
 for(const name of ['Edit','Enable','Disable','Rotate secret'])await expect(row.getByRole('button',{name,exact:true})).toHaveCount(0);
 await expect(row.getByRole('button',{name:'Delete',exact:true})).toBeVisible();
 await expect(page.getByRole('row',{name:/^Old bound deploy/})).toContainText('edge-app → old HTTPS target');
 expect(errors).toEqual([]);
 await context.close();
});
