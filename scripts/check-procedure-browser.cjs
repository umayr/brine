// Only used with synthetic loopback state from qualify-procedure-browser.py.
const {chromium}=require('playwright');
const fs=require('node:fs/promises');
const assert=require('node:assert/strict');
const [origin,dir,rev,mode]=process.argv.slice(2);
(async()=>{
 const browser=await chromium.launch();
 try {
  const page=await browser.newPage(); const {user,password}=JSON.parse(await fs.readFile(dir+'/data/credentials.json','utf8'));
  await page.goto(origin+'/login');await page.locator('[name=user]').fill(user);await page.locator('[name=password]').fill(password);await page.getByRole('button',{name:'Sign in'}).click();await page.waitForURL(url=>url.pathname!='/login');
  await page.goto(origin+'/settings/webhooks#incoming');if(mode==='issue'||mode==='revoke'){
    const csrf=await page.locator('meta[name=csrf-token]').getAttribute('content');
    const manage=async fields=>{const r=await page.request.post(origin+'/settings/general',{headers:{'X-CSRF-Token':csrf},data:{current_password:password,...fields}});assert.equal(r.status(),200);return r.json()};
    if(mode==='issue'){const grant=await manage({action:'create_key',scopes:['stacks:list'],ttl_days:1});await fs.writeFile(dir+'/reader',grant.token,{mode:0o600,flag:'wx'});await fs.writeFile(dir+'/reader-id',grant.key.id,{mode:0o600,flag:'wx'})}
    else await manage({action:'revoke_key',key_id:await fs.readFile(dir+'/reader-id','utf8')});
  }
  await page.getByRole('button',{name:'+ Create trigger',exact:true}).click();
  await page.getByLabel('Name',{exact:true}).fill('Scheduled browser check');const binding=page.getByLabel('Stack / execution target',{exact:true});await binding.selectOption({label:`Offline Procedure / ${rev} → Private Procedure runner (daily only)`});assert.equal(await page.getByLabel('Allowed action',{exact:true}).inputValue(),'procedure');
  const time=page.getByLabel('Local time',{exact:true});assert.equal(await time.evaluate(el=>el.required),true);const due=new Date(Date.now()+75000).toISOString().slice(11,16);await time.fill(due);await page.getByLabel('Time zone',{exact:true}).fill('UTC');await page.getByRole('button',{name:'Review trigger'}).click();const dialog=page.getByRole('dialog');assert.ok((await dialog.innerText()).includes('No incoming URL'));assert.ok((await dialog.innerText()).includes(rev));await dialog.getByRole('button',{name:'Confirm'}).click();
  const grant=page.locator('article').filter({hasText:'Scheduled browser check'});await grant.waitFor();assert.ok((await grant.innerText()).includes('Daily '+due));assert.equal(await grant.getByRole('button',{name:'Rotate secret'}).count(),0);
  const row=page.getByRole('row').filter({hasText:'Scheduled browser check'}).filter({hasText:mode==='revoke'?'runner_refused':'runner_confirmed'});await row.waitFor({timeout:100000});assert.ok((await row.innerText()).includes(mode==='revoke'?'rejected':'completed'));if(mode!=='revoke')assert.ok((await row.innerText()).includes('succeeded'));const id=await row.locator('td').first().locator('small').innerText();assert.match(id,/^[0-9a-f]{64}$/);
  await grant.getByRole('button',{name:'Delete',exact:true}).click();await dialog.getByRole('button',{name:'Confirm'}).click();await grant.waitFor({state:'detached'});console.log(id);
 } finally {await browser.close()}
})().catch(e=>{console.error(e.message);process.exitCode=1});
