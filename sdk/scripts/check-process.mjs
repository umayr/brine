// Run from sdk after npm ci && npm run build. The only engine endpoint is an absent fixture socket.
import assert from 'node:assert/strict';
import {spawn} from 'node:child_process';
import {once} from 'node:events';
import {randomUUID} from 'node:crypto';
import {mkdtemp, mkdir, writeFile, rm} from 'node:fs/promises';
import {createServer} from 'node:net';
import {homedir} from 'node:os';
import {join, resolve} from 'node:path';
import {setTimeout as sleep} from 'node:timers/promises';
import {BrineClient} from '../dist/index.js';

if (!process.argv[2]) throw Error('Pass the path to the compiled Brine binary');
const bin = resolve(process.argv[2]);
const dir = await mkdtemp(join(homedir(), '.brine-sdk-fixture-'));
let child, exited;
try {
  const name = `sdk-${randomUUID()}`;
  const stack = join(dir, 'stacks', name);
  await mkdir(stack, {recursive:true, mode:0o700});
  await writeFile(join(stack, 'meta.json'), '{"entrypoint":"app.pkl"}', {mode:0o600});
  const recipe = {slug:name,name:'SDK fixture',category:'Other',description:'Inventory check',created_at:'2026-01-01T00:00:00Z',updated_at:'2026-01-01T00:00:00Z'};
  const recipeDir = join(dir,'recipes',name);
  await mkdir(recipeDir,{recursive:true, mode:0o700});
  await writeFile(join(recipeDir,'meta.json'),JSON.stringify(recipe),{mode:0o600});
  await writeFile(join(recipeDir,'body.pkl'),'// synthetic body must not be listed',{mode:0o600});
  const probe = createServer();
  probe.listen(0,'127.0.0.1'); await once(probe,'listening');
  const {port} = probe.address(); await new Promise(resolve => probe.close(resolve));
  const origin = `http://127.0.0.1:${port}`, token = randomUUID();
  child = spawn(bin, ['--data-dir',dir,'--bind','127.0.0.1','--port',String(port),'--engine-socket',join(dir,'absent.sock')], {
    env:{HOME:dir,PATH:process.env.PATH,BRINE_API_TOKEN:token,BRINE_AUTH_PASSWORD:randomUUID()}, stdio:['ignore','ignore','pipe']
  });
  let diagnostic=''; child.stderr.on('data',b=>{diagnostic=(diagnostic+b).slice(-2000)});
  exited = once(child,'exit'); await once(child,'spawn');
  const client = new BrineClient({origin,token});
  let rows;
  for(let i=0;i<100;i++) {
    if(child.exitCode!==null || child.signalCode) throw Error(`Brine exited before readiness: ${diagnostic.replaceAll(token,'[redacted]')}`);
    try { rows = await client.listStacks({signal:AbortSignal.timeout(1000)}); break; }
    catch(e) { if(e.message!=='Brine request failed') throw e; await sleep(50); }
  }
  assert.deepEqual(rows?.map(({name,entrypoint})=>({name,entrypoint})),[{name,entrypoint:'app.pkl'}]);
  await assert.rejects(new BrineClient({origin,token:'not-the-key'}).listStacks(), e=>e.status===401);
  const recipes = await client.listRecipes({signal:AbortSignal.timeout(1000)});
  assert.deepEqual(recipes.find(r => r.slug === name), recipe);
  await assert.rejects(new BrineClient({origin,token:'not-the-key'}).listRecipes(), e=>e.status===401);
  console.log('Real Brine stack and recipe inventories and invalid bearer rejection passed');
} finally {
  if(child?.pid && child.exitCode===null && !child.signalCode) {child.kill('SIGTERM'); const timeout=setTimeout(()=>child.kill('SIGKILL'),5000); try{await exited}finally{clearTimeout(timeout)}}
  await rm(dir,{recursive:true,force:true});
}
