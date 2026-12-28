const { test, expect } = require('@playwright/test');
const root = process.env.BRINE_WEBHOOK_FIXTURE_BASE_URL;
test.skip(!root, 'Requires the disposable authenticated webhook fixture');

test('Webhooks manages real persisted configuration without executing or fabricating deliveries', async ({ browser }) => {
 const context = await browser.newContext({viewport:{width:1440,height:1000}}), page = await context.newPage(), errors=[];
 page.on('pageerror',e=>errors.push(e.message));
 await page.goto(root+'/login?next=%2Fsettings%2Fwebhooks');
 await page.getByLabel('Username',{exact:true}).fill('admin');await page.getByLabel('Password',{exact:true}).fill('fixture-only-not-a-secret');await page.getByRole('button',{name:'Sign in',exact:true}).click();
 await page.waitForURL('**/settings/webhooks');await expect(page.getByRole('heading',{name:'Endpoints',exact:true})).toBeVisible();
 await page.getByRole('button',{name:'Add endpoint',exact:true}).click();
 await page.getByLabel('Name',{exact:true}).fill('Browser receiver');await page.getByLabel('Address',{exact:true}).fill('https://hooks.example.test/brine');
 await page.getByRole('button',{name:'Save',exact:true}).click();await expect(page.locator('#hooks-form-error')).toContainText('Choose at least one event');
 await page.getByRole('checkbox',{name:'An operation ended',exact:true}).check();
 let releaseInventory, sawInventory;const inventoryHeld=new Promise(resolve=>releaseInventory=resolve), inventoryStarted=new Promise(resolve=>sawInventory=resolve);let creates=0;page.on('request',r=>{if(r.method()==='POST'&&r.url()===root+'/api/webhooks/endpoints')creates++;});
 await page.route('**/api/webhooks/',async route=>{sawInventory();await inventoryHeld;await route.continue();});
 await page.getByRole('button',{name:'Save',exact:true}).click();await inventoryStarted;await expect(page.getByRole('button',{name:'Save',exact:true})).toBeDisabled();await expect(page.getByLabel('Name',{exact:true})).toBeDisabled();await expect(page.getByLabel('Address',{exact:true})).toBeDisabled();await page.locator('#hooks-form').evaluate(f=>f.requestSubmit());expect(creates).toBe(1);releaseInventory();
 const dialog=page.getByRole('dialog');await expect(dialog.getByRole('heading',{name:'Save this signing secret'})).toBeVisible();await page.unroute('**/api/webhooks/');const secret=await dialog.locator('#hooks-secret').textContent();expect(secret).toMatch(/^[a-f0-9]{64}$/);await expect(dialog.getByRole('button',{name:'Copy the secret'})).toBeVisible();await dialog.getByRole('button',{name:'Done',exact:true}).click();expect((await page.content()).includes(secret)).toBe(false);
 await expect(page.getByRole('article',{name:'Browser receiver'})).toBeVisible();
 const csrf=await page.locator('meta[name=csrf-token]').getAttribute('content');
 expect((await context.request.post(root+'/api/webhooks/endpoints',{data:{name:'No CSRF'}})).status()).toBe(403);
 const inventory=await context.request.get(root+'/api/webhooks/');expect(inventory.status()).toBe(200);expect((await inventory.text()).includes(secret)).toBe(false);
 await page.getByRole('button',{name:'Send a test to Browser receiver'}).click();await dialog.getByRole('button',{name:'Send a test'}).click();
 const deliveries=page.getByRole('table',{name:'Deliveries, newest first'});await expect(deliveries).toContainText('pending');await deliveries.getByRole('button',{name:'A test',exact:true}).click();await expect(deliveries).toContainText('No attempts yet');await expect(deliveries).toContainText('webhook.test');
 // One that will be tried again says so in words.
 await page.route('**/api/webhooks/',async route=>{const response=await route.fetch(),body=await response.json();for(const d of body.deliveries)Object.assign(d,{status:'pending',attempts:1,http_status:0,error_category:'network_unavailable'});await route.fulfill({response,json:body});});
 await page.reload();await expect(deliveries).toContainText('Address not reached; will try again');await page.unroute('**/api/webhooks/');
 // A late failed details request must not replace a newly issued signing key.
 let finishOldDetails;const oldDetailsReady=new Promise(resolve=>{finishOldDetails=resolve;});let oldRoute;await page.route('**/api/webhooks/deliveries/*/attempts',route=>{oldRoute=route;finishOldDetails();});await page.reload();await page.getByRole('button',{name:'A test',exact:true}).click();await oldDetailsReady;await page.locator('#hooks-tabs').getByRole('link',{name:'Outgoing',exact:true}).click();await page.getByRole('button',{name:'Rotate secret of Browser receiver'}).click();await dialog.getByRole('button',{name:/^Rotate/}).click();await expect(dialog.getByRole('heading',{name:'Save this signing secret'})).toBeVisible();await oldRoute.fulfill({status:503,contentType:'application/json',body:'{"error":"Old attempt history unavailable"}'});await expect(dialog.getByRole('heading',{name:'Save this signing secret'})).toBeVisible();await dialog.getByRole('button',{name:'Done',exact:true}).click();await page.unroute('**/api/webhooks/deliveries/*/attempts');
 await page.locator('#hooks-tabs').getByRole('link',{name:'Incoming',exact:true}).click();await page.getByRole('button',{name:'Add trigger',exact:true}).click();await page.getByLabel('Name',{exact:true}).fill('Browser pipeline');await page.getByLabel('Action',{exact:true}).selectOption('plan');await page.getByRole('button',{name:'Save',exact:true}).click();await expect(dialog).toContainText('homepage');await expect(dialog).toContainText('Local (synthetic)');await dialog.getByRole('button',{name:'Save trigger'}).click();await expect(dialog.getByRole('heading',{name:'Save this signing secret'})).toBeVisible();await dialog.getByRole('button',{name:'Done',exact:true}).click();await expect(page.getByRole('article',{name:'Browser pipeline'})).toBeVisible();
 await page.getByRole('button',{name:'Add trigger',exact:true}).click();
 await page.getByLabel('Name',{exact:true}).fill('Daily fixture plan');await page.getByLabel('Daily at',{exact:true}).fill('03:45');await page.getByLabel('Time zone',{exact:true}).fill('Asia/Kathmandu');await page.getByRole('button',{name:'Save',exact:true}).click();await expect(dialog).toContainText('03:45 (Asia/Kathmandu)');await dialog.getByRole('button',{name:'Save trigger'}).click();
 const scheduled=page.getByRole('article',{name:'Daily fixture plan'});await expect(scheduled).toContainText('Daily 03:45 · Asia/Kathmandu');await expect(scheduled.getByRole('button',{name:/^Rotate secret/})).toHaveCount(0);await scheduled.getByRole('button',{name:'Remove Daily fixture plan'}).click();await dialog.getByRole('button',{name:'Remove trigger'}).click();await expect(scheduled).toHaveCount(0);
 // Delayed real rotations must not disclose a key into a different view,
 // a newer dialog, or a page restored after pagehide.
 for(const boundary of ['navigation','dialog','pagehide','draft']){
  await page.goto(root+'/settings/webhooks#outgoing');await page.getByRole('button',{name:'Refresh',exact:true}).click();await expect(page.locator('#hooks-view')).toHaveAttribute('aria-busy','false');await expect(page.getByRole('article',{name:'Browser receiver'})).toBeVisible();
  let held, response, signingKey, started;const ready=new Promise(resolve=>started=resolve);
  await page.route('**/api/webhooks/endpoints/*/rotate',async route=>{response=await route.fetch();expect(response.status()).toBe(200);signingKey=(await response.json()).secret;held=route;started();});
  await page.getByRole('button',{name:'Rotate secret of Browser receiver'}).click();await dialog.getByRole('button',{name:/^Rotate/}).click();await ready;
  if(boundary==='navigation')await page.locator('#hooks-tabs').getByRole('link',{name:'Deliveries',exact:true}).click();
  if(boundary==='draft'){await page.getByRole('button',{name:'Add endpoint',exact:true}).click();await page.getByLabel('Name',{exact:true}).fill('Preserve this newer draft');await expect(page.getByRole('button',{name:'Save',exact:true})).toBeDisabled();await expect(page.locator('#hooks-form-error')).toContainText('What you typed stays here');await page.locator('#hooks-form').evaluate(f=>f.dispatchEvent(new Event('submit',{bubbles:true,cancelable:true})));await expect(page.locator('#hooks-status')).toContainText('Another change is still being saved');}
  if(boundary==='dialog'){await page.getByRole('button',{name:'Send a test to Browser receiver'}).click();await expect(dialog.getByRole('heading',{name:'Send a test'})).toBeVisible();}
  if(boundary==='pagehide')await page.evaluate(()=>{window.dispatchEvent(new PageTransitionEvent('pagehide'));window.dispatchEvent(new PageTransitionEvent('pageshow'));});
  await held.fulfill({response});await expect(page.locator('#hooks-status')).toContainText('The new secret was not shown');await expect(page.locator('#hooks-secret')).toHaveCount(0);expect((await page.content()).includes(signingKey)).toBe(false);
  if(boundary==='draft'){await expect(page.getByLabel('Name',{exact:true})).toHaveValue('Preserve this newer draft');await expect(page.getByRole('button',{name:'Save',exact:true})).toBeEnabled();}
  if(boundary==='dialog')await expect(dialog.getByRole('heading',{name:'Send a test'})).toBeVisible();
  await page.unroute('**/api/webhooks/endpoints/*/rotate');if(await dialog.isVisible())await page.keyboard.press('Escape');
 }
 await page.goto(root+'/settings/webhooks#incoming');await page.getByRole('link',{name:'Unresolved requests',exact:true}).click();await expect(page.getByRole('heading',{name:'Unresolved requests',exact:true})).toBeVisible();await expect(page.getByRole('heading',{name:'No unresolved requests',exact:true})).toBeVisible();
 // UI contract check for cursor navigation and retired-trigger inspection.
 // Database retention and >200 real records are independently tested in Go.
 const retired={id:'req_old_retired',trigger_id:'trg_retired',idempotency_key:'old-blocker',status:'unknown',outcome:'unknown',updated_at:'2026-01-01T00:00:00Z',binding:{stack_id:'retained-stack',target_id:'retained-target',action:'stop'}};
 await page.route('**/api/webhooks/requests?**',async route=>{const cursor=new URL(route.request().url()).searchParams.get('cursor');await route.fulfill({json:{can_manage:true,requests:[cursor?{...retired,id:'req_old_second',idempotency_key:'second-blocker'}:retired],next_cursor:cursor?'':'req_old_retired'}});});
 await page.goto(root+'/settings/webhooks#incoming');await page.getByRole('link',{name:'Unresolved requests',exact:true}).click();await expect(page.locator('#hooks-view')).toContainText('old-blocker');await expect(page.locator('#hooks-view')).toContainText('removed trigger');await page.getByRole('link',{name:'Next',exact:true}).click();await expect(page.locator('#hooks-view')).toContainText('second-blocker');await page.getByRole('button',{name:'Release second-blocker'}).click();await expect(dialog.getByRole('button',{name:'Release the stack'})).toBeDisabled();await expect(dialog).toContainText('retained-stack');await expect(dialog).toContainText('retained-target');await expect(dialog).toContainText('req_old_second');await page.keyboard.press('Escape');await page.unroute('**/api/webhooks/requests?**');
 // Recovery reads must work on a fresh document even when aggregate inventory is broken.
 await page.goto(root+'/settings/webhooks#outgoing');await expect(page.getByRole('article',{name:'Browser receiver'})).toBeVisible();
 await page.route('**/api/webhooks/',route=>route.fulfill({status:503,json:{error:'Unrelated deliveries unavailable'}}));
 const cachedInventory=await (await context.request.get(root+'/api/webhooks/')).json();const cachedTrigger=cachedInventory.triggers[0];
 await page.route('**/api/webhooks/requests?**',route=>route.fulfill({json:{requests:[retired,{...retired,id:'req_matching_cached',trigger_id:cachedTrigger.id,idempotency_key:'matching-cached'}],next_cursor:'',can_manage:true}}));
 await page.getByRole('button',{name:'Refresh',exact:true}).click();await expect(page.getByRole('alert').filter({hasText:'Webhooks not readable'})).toBeVisible();await page.getByRole('link',{name:'Unresolved requests',exact:true}).click();await expect(page.locator('#hooks-view')).toContainText('trigger unknown');await expect(page.locator('#hooks-view')).not.toContainText(cachedTrigger.name);await expect(page.getByRole('row').filter({hasText:'matching-cached'})).toContainText('trigger unknown');await expect(page.getByRole('row').filter({hasText:'old-blocker'})).toContainText('trigger unknown');
 await page.goto(root+'/settings/webhooks?recovery=1#unresolved');await expect(page.locator('#hooks-view')).toContainText('old-blocker');await expect(page.locator('#hooks-view')).toContainText('trigger unknown');await page.getByRole('button',{name:'Release old-blocker'}).click();await expect(dialog).toContainText('retained-target');await page.keyboard.press('Escape');await page.unroute('**/api/webhooks/requests?**');await page.unroute('**/api/webhooks/');
 // Missing original bindings/actions must not silently become a different grant.
 const currentTriggers=await (await context.request.get(root+'/api/webhooks/')).json(),existingTrigger=currentTriggers.triggers[0];
 for(const missing of ['binding','action']){
  await page.route('**/api/webhooks/',async route=>{const response=await route.fetch(),body=await response.json();body.options_partial=true;body.triggers.find(t=>t.id===existingTrigger.id)[missing==='binding'?'target_id':'action']=missing==='binding'?'unavailable-old-target':'missing-action';await route.fulfill({response,json:body});});
  await page.goto(root+'/settings/webhooks#trigger/'+existingTrigger.id);await page.getByRole('button',{name:'Refresh',exact:true}).click();await expect(page.locator('#hooks-view')).toHaveAttribute('aria-busy','false');
  await expect(page.getByLabel(missing==='binding'?'Stack':'Action',{exact:true})).toHaveValue('');
  if(missing==='binding')await page.getByLabel('Action',{exact:true}).evaluate(s=>{s.add(new Option('plan','plan'));s.value='plan';});
  await page.locator('#hooks-form').evaluate(f=>f.dispatchEvent(new Event('submit',{bubbles:true,cancelable:true})));await expect(dialog).not.toBeVisible();
  if(missing==='binding')await page.getByLabel('Stack',{exact:true}).selectOption('0');
  await page.getByLabel('Action',{exact:true}).selectOption('plan');await page.getByRole('button',{name:'Save',exact:true}).click();await expect(dialog.getByRole('heading',{name:'Save trigger'})).toBeVisible();await page.keyboard.press('Escape');await page.unroute('**/api/webhooks/');
 }
 // Navigation during an inventory reload must also preserve a newer editor.
 await page.goto(root+'/settings/webhooks#outgoing');let readRoute,readResponse,readStarted;const reading=new Promise(resolve=>readStarted=resolve);
 await page.route('**/api/webhooks/',async route=>{readResponse=await route.fetch();readRoute=route;readStarted();});
 await page.getByRole('button',{name:'Rotate secret of Browser receiver'}).click();await dialog.getByRole('button',{name:/^Rotate/}).click();await reading;
 await page.getByRole('button',{name:'Add endpoint',exact:true}).click();await page.getByLabel('Name',{exact:true}).fill('Draft during inventory reload');await readRoute.fulfill({response:readResponse});await expect(page.locator('#hooks-status')).toContainText('The new secret was not shown');await expect(page.getByLabel('Name',{exact:true})).toHaveValue('Draft during inventory reload');await expect(page.locator('#hooks-secret')).toHaveCount(0);await page.unroute('**/api/webhooks/');
 // A persisted pageshow restarts an unresolved read invalidated by pagehide.
 await page.goto(root+'/settings/webhooks#incoming');let firstRead,firstResponse,firstStarted;const interrupted=new Promise(resolve=>firstStarted=resolve);let recoveryReads=0;
 await page.route('**/api/webhooks/requests?**',async route=>{recoveryReads++;if(recoveryReads===1){firstResponse=await route.fetch();firstRead=route;firstStarted();}else await route.continue();});
 await page.getByRole('link',{name:'Unresolved requests',exact:true}).click();await interrupted;await page.evaluate(()=>{window.dispatchEvent(new PageTransitionEvent('pagehide',{persisted:true}));window.dispatchEvent(new PageTransitionEvent('pageshow',{persisted:true}));});await expect(page.getByRole('heading',{name:'No unresolved requests',exact:true})).toBeVisible();await firstRead.fulfill({response:firstResponse});await expect(page.locator('#hooks-view')).toHaveAttribute('aria-busy','false');expect(recoveryReads).toBe(2);await page.unroute('**/api/webhooks/requests?**');
 // Preserve verified choices while visibly distinguishing missing remote probes.
 await page.route('**/api/webhooks/',async route=>{const response=await route.fetch(),body=await response.json();body.options_partial=true;await route.fulfill({response,json:body});});
 await page.goto(root+'/settings/webhooks#trigger');await page.getByRole('button',{name:'Refresh',exact:true}).click();await expect(page.locator('#hooks-view')).toContainText('Some stacks are missing');await expect(page.getByLabel('Stack',{exact:true})).toBeEnabled();await expect(page.getByLabel('Action',{exact:true})).toHaveValue('plan');await page.unroute('**/api/webhooks/');
 for(const theme of ['light','dark'])for(const width of [1440,390]){await page.evaluate(t=>window.setBrineTheme(t),theme);await page.setViewportSize({width,height:1000});for(const section of ['outgoing','incoming','deliveries']){await page.goto(root+'/settings/webhooks#'+section);await expect(page.locator('#hooks-view')).toHaveAttribute('aria-busy','false');await page.evaluate(t=>window.setBrineTheme(t),theme);await expect(page.locator('html')).toHaveAttribute('data-theme',theme);expect(await page.evaluate(()=>document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);await page.screenshot({path:test.info().outputPath(`webhooks-${section}-${theme}-${width}.png`),fullPage:true});}}
 await page.goto(root+'/settings/webhooks#outgoing');await page.getByRole('button',{name:'Refresh',exact:true}).click();await expect(page.locator('#hooks-view')).toHaveAttribute('aria-busy','false');await expect(page.getByRole('article',{name:'Browser receiver'})).toBeVisible();await page.getByRole('button',{name:'Pause Browser receiver'}).click();await expect(page.getByRole('button',{name:'Enable Browser receiver'})).toBeVisible();
 // Verify unavailable is not empty through a failing read, not fake success.
 await page.route('**/api/webhooks/',r=>r.fulfill({status:503,contentType:'application/json',body:'{"error":"Fixture read unavailable"}'}));await page.getByRole('button',{name:'Refresh',exact:true}).click();await expect(page.getByRole('alert').filter({hasText:'Webhooks not readable'})).toBeVisible();
 expect(errors).toEqual([]);expect(csrf).toBeTruthy();await context.close();
});

test('Add trigger names every action in words', async ({ browser }) => {
  const context = await browser.newContext(), page = await context.newPage();
  await page.goto(root + '/login?next=%2Fsettings%2Fwebhooks');
  await page.getByLabel('Username', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill('fixture-only-not-a-secret');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForURL('**/settings/webhooks');
  await page.route('**/api/webhooks/', async route => {
    const response = await route.fetch(), json = await response.json();
    for (const option of json.options) option.actions = ['git-sync', 'git-push', 'plan'];
    await route.fulfill({ response, json });
  });
  await page.goto(root + '/settings/webhooks#incoming');
  await page.getByRole('button', { name: 'Refresh', exact: true }).click();
  await page.getByRole('button', { name: 'Add trigger', exact: true }).click();
  const action = page.getByLabel('Action', { exact: true });
  await expect(action.locator('option')).toHaveText(['Git sync', 'Git push', 'plan']);
  await page.getByLabel('Name', { exact: true }).fill('Sync');
  await page.getByRole('button', { name: 'Save', exact: true }).click();
  await expect(page.getByRole('dialog')).toContainText('It may ask for Git sync of');
  await context.close();
});
