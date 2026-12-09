// Launched only by qualify-member-recovery.py; no trace, screenshot or mail logging.
const fs = require('node:fs/promises');
const assert = require('node:assert/strict');
const {chromium} = require('playwright');
const [origin,dir] = process.argv.slice(2);
async function main(){
 const browser=await chromium.launch({headless:true});
 try {
 const owner=await browser.newPage(); await owner.goto(origin+'/login');
 const {user,password}=JSON.parse(await fs.readFile(dir+'/data/credentials.json','utf8'));
 async function login(page,u,p){await page.locator('[name=user]').fill(u);await page.locator('[name=password]').fill(p);await page.getByRole('button',{name:'Sign in'}).click()}
 await login(owner,user,password);await owner.goto(origin+'/settings/general');
 const csrf=await owner.locator('meta[name=csrf-token]').getAttribute('content');const issued=await owner.request.post(origin+'/settings/general',{headers:{'X-CSRF-Token':csrf},data:{action:'invite_member',current_password:password,member:{login:'reader',role:'viewer',stacks:['media']}}});assert.equal(issued.status(),200);
 const member=await browser.newPage();await member.goto(origin+'/accept-invitation');const old='initial synthetic passphrase',fresh='changed synthetic passphrase';await member.locator('[name=login]').fill('reader');await member.locator('[name=code]').fill((await issued.json()).invite_token);await member.locator('[name=password]').fill(old);await member.getByRole('button',{name:'Accept invitation'}).click();await login(member,'reader',old);
 async function code(n){for(let i=0;i<100;i++){try {const s=await fs.readFile(`${dir}/mail-${n}`,'utf8');if(/^[A-Za-z0-9_-]{43}$/.test(s))return s}catch(e){if(e.code!=='ENOENT')throw e}await new Promise(r=>setTimeout(r,50))}throw Error('fixture email not received')}
 assert.equal((await member.request.post(origin+'/member/recovery',{form:{action:'enroll',address:'other@example.invalid',password:old}})).status(),403);
 await member.getByLabel('Recovery email').fill('reader@example.invalid');await member.getByLabel('Current password').fill(old);await member.getByRole('button',{name:'Send verification code'}).click();await member.getByLabel('Mailbox verification code').fill(await code(1));await member.getByRole('button',{name:'Confirm mailbox'}).click();await member.getByText('Mailbox verified.').waitFor();
 const anon=await browser.newPage();await anon.goto(origin+'/login');await anon.getByRole('link',{name:'Forgot your member password?'}).click();await anon.locator('form').first().getByLabel('Member username').fill('reader');await anon.getByRole('button',{name:'Request recovery code'}).click();await anon.getByText('If the member has a verified mailbox', {exact:false}).waitFor();const acceptedPage=await anon.locator('main').innerText();const unknown=await anon.request.post(origin+'/recover-member',{form:{action:'request',login:'unregistered'}});assert.equal(unknown.status(),202);assert((await unknown.text()).includes(acceptedPage.split('\n')[0]));await anon.getByRole('link',{name:'Enter recovery code'}).click();const form=anon.locator('form').last(),reset=await code(2);await form.getByLabel('Member username').fill('reader');await form.getByLabel('Recovery code').fill(reset);await form.getByLabel('New password').fill(fresh);await form.getByRole('button',{name:'Reset password'}).click();await anon.waitForURL('**/login');await member.goto(origin+'/');assert.equal(new URL(member.url()).pathname,'/login');
 await login(anon,'reader',old);await anon.getByText('Invalid username or password.').waitFor();await login(anon,'reader',fresh);await anon.getByRole('heading',{name:'My stacks'}).waitFor();assert.equal((await anon.request.post(origin+'/recover-member',{form:{action:'redeem',login:'reader',code:reset,password:'another synthetic password'}})).status(),403);
 console.log('PASS: browser enrollment, verified TLS mailbox, anonymous request, reset, old-session invalidation, old password denial, new login and replay denial');
 }finally{await browser.close()}
}
main().catch(e=>{console.error('browser qualification failed:',e.name);process.exitCode=1});
