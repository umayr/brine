const { test, expect } = require('@playwright/test');
const { execFileSync } = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');

test('mobile logs announce endings and no reveal control exists', async ({ page }) => {
  await page.setViewportSize({width: 320, height: 640});
  const fixture = path.join(os.tmpdir(), `brine-mobile-${process.pid}.html`);
  try {
    execFileSync('go', ['test', './internal/remoteui', '-run', '^TestBrowserFixture$', '-count=1'], {env:{...process.env, BRINE_REMOTE_FIXTURE:fixture}});
    const html = fs.readFileSync(fixture, 'utf8');
    let sessionChecks=0, logCalls=0;
    await page.route('http://remote.test/**', async route => {
      const url = route.request().url();
      if (url.endsWith('/remote/session')) {
        sessionChecks++;
        await route.fulfill(sessionChecks === 1 ? {contentType:'application/json',body:JSON.stringify({remainingMs:60000})} : {status:403,body:'denied'});
      } else if (url.endsWith('/remote/reveal')) {
        await route.fulfill({contentType:'application/json',body:JSON.stringify([{key:'TOKEN',value:'secret-value'}])});
      } else if (url.endsWith('/remote/logs')) {
        logCalls++;
        const end = logCalls === 1 ? {type:'end',reason:'byte_limit'} : {type:'error',reason:'incomplete'};
        await route.fulfill({contentType:'application/x-ndjson',body:JSON.stringify({type:'chunk',stream:'stdout',bytesBase64:'aGVsbG8='})+'\n'+JSON.stringify(end)+'\n'});
      } else await route.fulfill({contentType:'text/html',body:html});
    });
    await page.goto('http://remote.test/remote/inspect');
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBeTruthy();
    await expect(page.getByRole('button',{name:'Reveal values'})).toHaveCount(0);
    await page.getByRole('button',{name:'Show last 100 log lines'}).click();
    await expect(page.locator('#log-output')).toHaveText('hello');
    await expect(page.getByRole('status')).toContainText('byte_limit');
    await page.getByRole('button',{name:'Show last 100 log lines'}).click();
    await expect(page.getByRole('status')).toContainText('incomplete');
  } finally { if (fs.existsSync(fixture)) fs.unlinkSync(fixture); }
});

test('remote logs do not auto-retry; an explicit reload owns the log view', async ({page}) => {
  const dir=fs.mkdtempSync(path.join(os.tmpdir(),'brine-remote-logs-'));
  try {
    const fixture=path.join(dir,'inspect.html');
    execFileSync('go',['test','./internal/remoteui','-run','^TestBrowserFixture$','-count=1'],{env:{...process.env, BRINE_REMOTE_FIXTURE:fixture}});
    const html=fs.readFileSync(fixture,'utf8');
    await page.route('http://remote.test/remote/inspect',route=>route.fulfill({contentType:'text/html',body:html}));
    await page.addInitScript(()=>{
      // Deliberately delay a prior read across abort to exercise ownership of async callbacks.
      window.logReads=[];
      window.fetch=(_url, options)=>new Promise(resolve=>window.logReads.push({resolve,signal:options.signal,follow:options.body.get('follow')}));
    });
    await page.goto('http://remote.test/remote/inspect');
    const read=page.getByRole('button',{name:'Show last 100 log lines'});
    const status=page.getByRole('status');
    const output=page.locator('#log-output');
    const finish=(index,text,terminal,status=200)=>page.evaluate(({index,text,terminal,status})=>{
      const chunk={type:'chunk',bytesBase64:btoa(text)};
      const body=[chunk,...(terminal?[terminal]:[])].map(value=>JSON.stringify(value)+'\n').join('');
      window.logReads[index].resolve(new Response(body,{status}));
    },{index,text,terminal,status});

    await read.click();
    await finish(0,'first tail',null);
    await expect(output).toHaveText('first tail');
    await expect(status).toHaveText('Log stream incomplete: missing end');
    expect(await page.evaluate(()=>window.logReads.length)).toBe(1);
    await page.getByLabel('Follow live logs', {exact:false}).check();
    await read.click();
    await read.click();
    expect(await page.evaluate(()=>window.logReads[1].signal.aborted && window.logReads[2].follow==='yes')).toBe(true);
    await finish(2,'fresh tail',{type:'end',reason:'complete'});
    await expect(output).toHaveText('fresh tail');
    await expect(status).toHaveText('Log stream ended: complete');
    await finish(1,'superseded failure',null,503);
    await expect(output).toHaveText('fresh tail');
    await expect(status).toHaveText('Log stream ended: complete');

    await read.click();
    await page.getByRole('button',{name:'Stop logs'}).click();
    expect(await page.evaluate(()=>window.logReads[3].signal.aborted)).toBe(true);
    await finish(3,'after stop',{type:'end',reason:'complete'});
    await expect(output).toBeEmpty();
    await expect(status).toHaveText('Logs stopped; stream incomplete');
    expect(await page.evaluate(()=>window.logReads.length)).toBe(4);
  } finally { fs.rmSync(dir,{recursive:true,force:true}); }
});

test('remote memory distinguishes unsupported, zero, stale and unavailable', async ({page}) => {
  const dir=fs.mkdtempSync(path.join(os.tmpdir(),'brine-remote-memory-'));
  try {
    const fixture=path.join(dir,'inspect.html');
    execFileSync('go',['test','./internal/remoteui','-run','^TestBrowserFixture$','-count=1'],{env:{...process.env, BRINE_REMOTE_FIXTURE:fixture}});
    await page.clock.install();
    await page.setViewportSize({width: 320, height: 640});
    const html=fs.readFileSync(fixture,'utf8');
    let requests=0;
    await page.route('http://remote.test/**', async route => {
      if (new URL(route.request().url()).pathname!=='/remote/container-memory') return route.fulfill({contentType:'text/html',body:html});
      expect(route.request().method()).toBe('GET');
      expect(new URL(route.request().url()).searchParams.get('container')).toMatch(/^[a-f0-9]{64}$/);
      requests++;
      if (requests===1) return route.fulfill({status:501});
      if (requests===3) return route.fulfill({status:503});
      return route.fulfill({json:{memoryUsageBytes:0,observedAt:'2026-12-07T12:00:00Z'}});
    });
    await page.goto('http://remote.test/remote/inspect');
    const refresh=page.getByRole('button',{name:'Refresh memory'});
    const status=page.locator('#memory-status');
    const sample=page.locator('#memory-sample');
    expect(requests).toBe(0);
    await refresh.click();
    await expect(status).toContainText('does not support');
    await expect(sample).toBeHidden();
    await refresh.click();
    await expect(page.locator('#memory-value')).toHaveText('0 bytes');
    await expect(page.locator('#memory-observed')).toHaveAttribute('datetime','2026-12-07T12:00:00Z');
    await page.clock.fastForward(10001);
    await expect(status).toContainText('Stale snapshot');
    await refresh.click();
    await expect(status).toHaveText('Container memory unavailable.');
    await expect(sample).toBeHidden();
    expect(requests).toBe(3);
    expect(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth)).toBeTruthy();
  } finally { fs.rmSync(dir,{recursive:true,force:true}); }
});

test('remote metrics snapshots are manual and preserve exact readings on mobile', async ({page}) => {
  const dir=fs.mkdtempSync(path.join(os.tmpdir(),'brine-remote-metrics-'));
  try {
    const fixture=path.join(dir,'inspect.html');
    execFileSync('go',['test','./internal/remoteui','-run','^TestBrowserFixture$','-count=1'],{env:{...process.env,BRINE_REMOTE_FIXTURE:fixture}});
    const html=fs.readFileSync(fixture,'utf8');
    const observedAt='2026-12-07T12:00:00Z';
    let metricsCalls=0, memoryCalls=0;
    await page.clock.install();
    await page.setViewportSize({width:320,height:640});
    await page.route('http://remote.test/**',async route=>{
      const url=new URL(route.request().url());
      if(url.pathname==='/remote/container-memory') {
        memoryCalls++;
        return route.fulfill({json:{memoryUsageBytes:16,observedAt}});
      }
      if(url.pathname!=='/remote/container-metrics') return route.fulfill({contentType:'text/html',body:html});
      expect(route.request().method()).toBe('GET');
      expect(url.searchParams.get('container')).toMatch(/^[a-f0-9]{64}$/);
      metricsCalls++;
      if(metricsCalls===1)return route.fulfill({status:501});
      if(metricsCalls===4)return route.fulfill({status:503});
      const values=metricsCalls===3 ? [null,null,null,null] : [12500,'18446744073709551615','0',null];
      const [cpuBasisPoints,memoryUsageBytes,networkRxBytes,networkTxBytes]=values;
      return route.fulfill({json:{cpuBasisPoints,memoryUsageBytes,networkRxBytes,networkTxBytes,observedAt}});
    });
    await page.goto('http://remote.test/remote/inspect');
    await page.clock.fastForward(15000);
    expect(metricsCalls).toBe(0);
    const refresh=page.getByRole('button',{name:'Refresh metrics'});
    const status=page.locator('#metrics-status'), sample=page.locator('#metrics-sample');
    await refresh.click();
    await expect(status).toContainText('does not support');
    await expect(sample).toBeHidden();
    expect(memoryCalls).toBe(0); // No automatic fallback.
    await page.getByRole('button',{name:'Refresh memory'}).click();
    await expect(page.locator('#memory-value')).toHaveText('16 bytes');
    await refresh.click();
    await expect(page.locator('#metrics-cpu')).toHaveText('125.00%');
    await expect(page.locator('#metrics-memory')).toHaveText('18446744073709551615 bytes');
    await expect(page.locator('#metrics-rx')).toHaveText('0 bytes');
    await expect(page.locator('#metrics-tx')).toHaveText('Unavailable');
    await expect(page.locator('#metrics-observed')).toHaveAttribute('datetime',observedAt);
    expect(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth)).toBeTruthy();
    await page.clock.fastForward(15000);
    await expect(status).toContainText('Stale snapshot');
    expect(metricsCalls).toBe(2);
    await refresh.click();
    await expect(status).toHaveText('No metrics available in this snapshot.');
    await expect(page.locator('#metrics-cpu')).toHaveText('Unavailable');
    await refresh.click();
    await expect(status).toHaveText('Container metrics unavailable.');
    await expect(sample).toBeHidden();
    expect(metricsCalls).toBe(4);
    expect(memoryCalls).toBe(1);
  } finally {fs.rmSync(dir,{recursive:true,force:true});}
});

test('short session shows no reveal control', async ({page}) => {
  const fixture = path.join(os.tmpdir(), `brine-expiry-${process.pid}.html`);
  try {
    execFileSync('go',['test','./internal/remoteui','-run','^TestBrowserFixture$','-count=1'],{env:{...process.env,BRINE_REMOTE_FIXTURE:fixture}});
    const html=fs.readFileSync(fixture,'utf8');
    await page.route('http://remote.test/**',async route=>{
      const url=route.request().url();
      if(url.endsWith('/remote/session')) await route.fulfill({contentType:'application/json',body:JSON.stringify({remainingMs:1800})});
      else if(url.endsWith('/remote/reveal')) await route.fulfill({contentType:'application/json',body:JSON.stringify([{key:'TOKEN',value:'secret-value'}])});
      else await route.fulfill({contentType:'text/html',body:html});
    });
    await page.goto('http://remote.test/remote/inspect');
    await expect(page.getByRole('button',{name:'Reveal values'})).toHaveCount(0);
    await expect(page.locator('#values')).toHaveCount(0);
  } finally { if (fs.existsSync(fixture)) fs.unlinkSync(fixture); }
});
