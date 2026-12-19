// Qualify packaged local attempt recovery against an isolated synthetic Docker API.
'use strict';
const {spawnSync}=require('node:child_process');
const fs=require('node:fs'), path=require('node:path'), os=require('node:os'), http=require('node:http');
const assert=require('node:assert/strict');
const {chromium,expect}=require('@playwright/test');
function docker(...args) {
 const r=spawnSync('docker',args,{encoding:'utf8',timeout:30000});
 if(r.status!==0) throw Error('docker '+args[0]+' failed: '+(r.stderr||r.error?.message||'').slice(-1000));
 return r.stdout.trim();
}
async function main() {
 assert.equal(process.platform,'linux'); assert.equal(process.env.GITHUB_ACTIONS,'true');
 assert.equal(process.env.RUNNER_ENVIRONMENT,'github-hosted');
 assert.ok(!process.env.DOCKER_HOST && !process.env.DOCKER_CONTEXT && !process.env.DOCKER_TLS_VERIFY && !process.env.DOCKER_CERT_PATH,'Docker overrides forbidden');
 assert.equal(docker('context','show'),'default');
 const ctx=JSON.parse(docker('context','inspect','default'));
 assert.equal(ctx[0].Endpoints.docker.Host,'unix:///var/run/docker.sock');
 process.umask(0o077);
 const root=fs.mkdtempSync(path.join(os.tmpdir(),'brine-attempt-ci-'));
 const local=n=>path.join(root,n);
 for(const dir of ['data','attempts','engine']) fs.mkdirSync(local(dir),{mode:0o700});
 const name='attempt-demo', stack='/stacks/'+name, sourceMarker='synthetic-source-marker', password='synthetic-browser-password', token='synthetic-api-token';
 const src='amends "package://pkg.ushd.ca/dill@0.23.0#/dill.pkl"\nconfig { name = "'+name+'"; engine = "docker" }\n// '+sourceMarker+'\n';
 const planName='plan-guard-demo', planStack='/stacks/'+planName;
 // A self-contained fixture via the normal Pkl JSON contract; no package fetch.
 const planSource=`output {
  renderer = new JsonRenderer {}
  value = new Dynamic {
    config = new Dynamic {
      name = "${planName}"
      engine = "docker"
      services = new Mapping { ["planned-app"] = new Dynamic { image = "alpine:3.22" } }
    }
  }
 }
 `;
 let held,holdNext=false,matchingReads=0,planReads=0,writes=0,cid,browser;
 const sockets=new Set();
 const engine=http.createServer((req,res)=>{
  if(!['GET','HEAD'].includes(req.method)){writes++;res.writeHead(405).end();return}
  const url=new URL(req.url,'http://fixture');
  const p=url.pathname.replace(/^\/v\d+\.\d+(?=\/)/,'');
  if(p==='/_ping'){res.setHeader('API-Version','1.47');res.end('OK');return}
  if(req.method==='GET' && p==='/containers/json'){
   let filters={}; try{filters=JSON.parse(url.searchParams.get('filters')||'{}')}catch{res.writeHead(400).end();return}
   const labels=filters.label;
   const named=stackName=>Array.isArray(labels)?labels.includes('dill.stack='+stackName):!!(labels && typeof labels==='object' && Object.hasOwn(labels,'dill.stack='+stackName));
   if(named(planName)) planReads++;
   if(named(name)){matchingReads++;if(holdNext){holdNext=false;held=res;return}}
   res.setHeader('Content-Type','application/json');res.end('[]');return;
  }
  // Dill 0.26.0 looks for a state marker volume before a lifecycle command,
  // and refuses when it cannot tell. This engine has none.
  if(req.method==='GET' && p==='/volumes'){res.setHeader('Content-Type','application/json');res.end('{"Volumes":[],"Warnings":null}');return}
  if(req.method==='GET' && /^\/networks\/[^/]+$/.test(p)){res.writeHead(404,{'Content-Type':'application/json'}).end('{"message":"not found"}');return}
  res.writeHead(404).end();
 });
 engine.on('connection',s=>{sockets.add(s);s.on('close',()=>sockets.delete(s))});
 try {
  await new Promise((resolve,reject)=>engine.once('error',reject).listen(local('engine/target.sock'),resolve));
  const mounts=['--user',process.getuid()+':'+process.getgid(),'-v',local('data')+':/data','-v',local('attempts')+':/attempts','-v',local('engine')+':/fixture-engine:ro'];
  const flags=['--engine-socket','/fixture-engine/target.sock','--local-attempt-history-dir','/attempts'];
  docker('run','--rm',...mounts,'brine:ci',...flags,'--init-local-attempt-history');
  let base;
  async function start(){
   cid=docker('run','-d','-p','127.0.0.1::8080',...mounts,'brine:ci',...flags,'--bind','0.0.0.0','--auth-user','operator','--auth-password',password,'--api-token',token);
   try {
    const port=docker('port',cid,'8080/tcp');assert.match(port,/^127\.0\.0\.1:\d+$/);base='http://'+port;
    await expect.poll(async()=>{try{return (await fetch(base+'/api/health',{signal:AbortSignal.timeout(1000)})).status}catch{return 0}},{timeout:20000}).toBe(200);
   } catch (err) {
    console.error(docker('logs',cid).split(password).join('[redacted]').split(token).join('[redacted]').slice(-2000));
    throw err;
   }
  }
  function kill(){docker('kill','--signal','KILL',cid);docker('rm',cid);cid=undefined}
  await start();
  const api=(method,route,data)=>fetch(base+route,{method,headers:{Authorization:'Bearer '+token,'Content-Type':'application/json'},body:data===undefined?undefined:JSON.stringify(data),signal:AbortSignal.timeout(10000)});
  assert.equal((await api('POST','/api/stacks/',{name,pkl_content:src})).status,201);
  browser=await chromium.launch();let context=await browser.newContext(),page=await context.newPage(),posts=0;
  function watch(p){p.on('request',r=>{if(r.method()==='POST' && new URL(r.url()).pathname==='/api'+stack+'/down')posts++})}
  watch(page);
  async function login(p,destination=stack){
  await p.goto(base+'/login?next='+encodeURIComponent(destination));
  await p.locator('[name="user"]').fill('operator');await p.locator('[name="password"]').fill(password);
  await p.getByRole('button',{name:/sign in/i}).click();
  await expect(p).toHaveURL(base+destination);
 }
 const attemptPanel=p=>p.getByRole('region',{name:'Local lifecycle attempts'});
const attemptRows=panel=>panel.locator('tbody tr.ui-row');
async function expectAttempt(row,actor,outcome){await expect(row.locator('td').nth(1)).toContainText(outcome);await expect(row.locator('td').nth(2)).toHaveText(actor)}
  async function down(p){await p.getByRole('button',{name:'Down',exact:true}).click();await p.getByRole('dialog',{name:'Run down'}).getByRole('button',{name:'Confirm'}).click()}
  const ledgerPath=local('attempts/ledger.json');
  assert.equal((await api('POST','/api/stacks/',{name:planName,pkl_content:planSource})).status,201);
  async function reviewPlan() {
   const rendered=page.waitForResponse(r=>new URL(r.url()).pathname==='/web'+planStack+'/plan');
   await page.getByRole('button',{name:'Plan',exact:true}).click();
   const response=await rendered;
   assert.equal(response.status(),200);
   const tag=response.headers()['x-brine-plan-inputs'];
   assert.ok(tag && /^[0-9a-f]{64}$/.test(tag),'plan did not return a managed-input tag');
   await expect(page.locator('#plan-result')).toContainText('planned-app');
   await expect(page.locator('#plan-result')).toContainText('create');
   return tag;
  }
  async function assertStale(tag) {
   const beforeReads=planReads, beforeWrites=writes, beforeLedger=fs.readFileSync(ledgerPath,'utf8');
   const csrf=await page.locator('meta[name="csrf-token"]').getAttribute('content');
   assert.ok(csrf,'signed-in browser did not have a CSRF token');
   const res=await page.request.post(base+'/api'+planStack+'/up',{headers:{'X-CSRF-Token':csrf,'X-Brine-Plan-Inputs':tag}});
   assert.equal(res.status(),412,'stale tag must be rejected by the lifecycle precondition');
   assert.equal(res.headers()['x-brine-plan-stale'],'true');
   assert.equal(planReads,beforeReads,'a stale request reached a stack engine lookup');
   assert.equal(writes,beforeWrites,'a stale request reached a runtime write');
   assert.equal(fs.readFileSync(ledgerPath,'utf8'),beforeLedger,'a rejected request recorded a lifecycle attempt');
  }
  await login(page,planStack);
  const first=await reviewPlan();
  assert.equal((await api('PUT','/api'+planStack+'/',{pkl_content:planSource+'// revised source\n'})).status,200);
  await assertStale(first);
  await page.reload();
  const revised=await reviewPlan();
  assert.notEqual(revised,first);
  await context.close();
  docker('stop','-t','10',cid);docker('rm',cid);cid=undefined;
  const beforeRestart=planReads;
  await start();
  assert.equal(planReads,beforeRestart,'restart repeated a plan lookup');
  context=await browser.newContext();page=await context.newPage();watch(page);
  await login(page,planStack);
  await assertStale(revised);
  assert.notEqual(await reviewPlan(),revised);
  assert.equal(writes,0);
  console.log('Packaged plan input guard: edit and restart rejected the old tag without a runtime write or lifecycle attempt; a new read-only plan succeeded.');
  await page.goto(base+stack);
  await down(page);await expect(page.locator('#action-status')).toHaveText('complete',{timeout:30000});
  await page.goto(base+stack+'?tab=history');
  await expect(attemptRows(attemptPanel(page))).toHaveCount(1);
  await expectAttempt(attemptRows(attemptPanel(page)).first(),'operator','Returned without an error');
  assert.equal((await page.request.post(base+'/api'+stack+'/down')).status(),403,'missing CSRF reached attempt admission');
  holdNext=true;await down(page);
  await expect.poll(()=>!!held,{timeout:30000}).toBe(true);
  function ledger(){try{return JSON.parse(fs.readFileSync(ledgerPath,'utf8'))}catch{return null}}
  await expect.poll(()=>{const l=ledger();return !!l && l.version===1 && l.records.length===2 && l.records.some(r=>r.state==='pending') && l.records.some(r=>r.state==='returned_ok')},{timeout:15000}).toBe(true);
  const raw=fs.readFileSync(ledgerPath,'utf8');for(const marker of [sourceMarker,password,token,src]) assert.ok(!raw.includes(marker),'ledger contains sensitive marker');
  assert.equal(posts,2);assert.equal(writes,0);
  kill();held.destroy();held=undefined;await context.close();
  const before=matchingReads;await start();context=await browser.newContext();page=await context.newPage();watch(page);
  await login(page,'/stacks');
  assert.equal((await page.request.get(base+stack)).status(),503,'the interrupted workspace must remain fenced');
  await page.getByRole('link',{name:'Lifecycle attempts for '+name}).click();
  await expect(page).toHaveURL(base+stack+'/attempts');
  const recovered=attemptPanel(page), rows=attemptRows(recovered);
  await expect(rows).toHaveCount(2);
  await expectAttempt(rows.nth(0),'operator','Unknown — inspect the original target before retrying');
  await expectAttempt(rows.nth(1),'operator','Returned without an error');
  await expect(recovered.getByRole('link',{name:/retry/i})).toHaveCount(0);
  await expect(recovered.locator('[hx-post]')).toHaveCount(0);
  assert.equal((await api('GET','/web'+stack+'/local-attempts')).status,403);
  await recovered.getByRole('button',{name:'Refresh attempts'}).click();
  await expect(rows.nth(0)).toContainText('Unknown — inspect the original target before retrying');
  assert.equal(posts,2);assert.equal(writes,0);
  assert.equal(matchingReads,before,'restart or history read reissued an engine lookup for Down');
  assert.equal(fs.readFileSync(ledgerPath,'utf8'),raw,'restart or history read rewrote the attempt evidence');
  const body=await recovered.innerText();for(const marker of [password,token,sourceMarker]) assert.ok(!body.includes(marker),'credential/source reflected');
  console.log('Packaged local attempt history: returned observation and interrupted unknown survived restart; no replay, ledger rewrite or engine mutations.');
 } finally {
  if(held) held.destroy();for(const s of sockets)s.destroy();
  if(browser) await browser.close().catch(()=>{});
  if(cid) try{docker('rm','-f',cid)}catch(e){console.error(e.message)}
  await new Promise(resolve=>engine.close(resolve));
  fs.rmSync(root,{recursive:true,force:true});
 }
}
main().catch(e=>{console.error(e.stack||e);process.exitCode=1});
