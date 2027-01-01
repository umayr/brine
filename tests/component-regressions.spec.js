const {test,expect}=require('@playwright/test');
const { stackPath } = require('./helpers/stack.cjs');
const baseURL=process.env.BRINE_FIXTURE_BASE_URL;
test.skip(!baseURL,'Read-only fixture required');

test('default text and semantic status palettes have readable contrast in both themes',async({page})=>{
  await page.goto(new URL('/settings',baseURL).href);
  for(const theme of ['dark','light']){
    await page.locator(`[data-pref="theme:${theme}"]`).click();
    const ratios=await page.evaluate(()=>{
      const css=getComputedStyle(document.documentElement);
      const channels=name=>{const hex=css.getPropertyValue(name).trim();if(!/^#[0-9a-f]{6}$/i.test(hex))throw Error(name+': '+hex);return[1,3,5].map(i=>parseInt(hex.slice(i,i+2),16)/255);};
      const luminance=rgb=>rgb.map(v=>v<=.04045?v/12.92:((v+.055)/1.055)**2.4).reduce((s,v,i)=>s+v*[.2126,.7152,.0722][i],0);
      const contrast=(a,b)=>{const x=luminance(a),y=luminance(b);return(Math.max(x,y)+.05)/(Math.min(x,y)+.05)};
      const out={};
      for(const fg of ['--text-default','--text-muted','--text-dim'])for(const bg of ['--surface-bg','--surface-panel'])out[fg+' on '+bg]=contrast(channels(fg),channels(bg));
      // A notice's tint on the page or a panel: its words are ordinary ones, and its tone draws only the mark and line.
      const tint=parseFloat(css.getPropertyValue('--pal-tint'))/100;
      for(const name of ['warn','err','info'])for(const bg of ['--surface-bg','--surface-panel']){
        const tone=channels('--status-'+name),under=tone.map((v,i)=>v*tint+channels(bg)[i]*(1-tint));
        for(const fg of ['--text-default','--text-muted'])out[fg+' on the '+name+' tint, '+bg]=contrast(channels(fg),under);
        out['the '+name+' mark on its tint, '+bg]=contrast(tone,under)*1.5; // 3:1 is enough for a mark
      }
      const ok=channels('--status-ok'),panel=channels('--surface-panel');out['ok badge']=contrast(ok,ok.map((v,i)=>v*.1+panel[i]*.9));
      out['a field\'s border']=contrast(channels('--line-control'),channels('--surface-bg'))*1.5; // 3:1 is enough for a line
      return out;
    });
    for(const[role,ratio]of Object.entries(ratios))expect(ratio,theme+' '+role).toBeGreaterThanOrEqual(4.5);
  }
});

test('editing the served theme file customizes every palette without regenerating components',async({page})=>{
  await page.route('**/static/theme.css*',async route=>{
    const response=await route.fetch();
    const body=(await response.text()).replace(/--accent\s*:[^;]+;/,'--accent: #267bd2;').replace(/--radius-control\s*:[^;]+;/,'--radius-control: 11px;');
    await route.fulfill({response,body});
  });
  await page.goto(new URL('/settings',baseURL).href);
  for(const accent of ['sage','rose','glacier']){
    await page.locator(`label:has(input[name="brine-accent"][value="${accent}"])`).click();
    await expect(page.locator('.ui-button-primary').first()).toHaveCSS('background-color','rgb(38, 123, 210)');
    await expect(page.locator('.ui-button-primary').first()).toHaveCSS('border-radius','11px');
  }
});

test('editor typography and colors use the same live theme without replacing content',async({page})=>{
  await page.goto(new URL(`${stackPath('observability')}/edit`,baseURL).href);
  await expect(page.locator('.cm-editor')).toBeVisible();
  const dimensions=await page.evaluate(()=>{
    const root=getComputedStyle(document.documentElement),body=getComputedStyle(document.body),editor=getComputedStyle(document.querySelector('.cm-editor'));
    return{root:parseFloat(root.fontSize),configuredRoot:parseFloat(root.getPropertyValue('--font-size-root')),body:body.fontSize,editor:editor.fontSize};
  });
  expect(dimensions.root).toBe(dimensions.configuredRoot);expect(dimensions.editor).toBe(dimensions.body);
  const text=await page.locator('.cm-content').innerText();
  await page.evaluate(()=>document.documentElement.style.setProperty('--editor-bg','#112233'));
  await expect(page.locator('.cm-editor')).toHaveCSS('background-color','rgb(17, 34, 51)');
  await expect.poll(()=>page.locator('.cm-content').innerText()).toBe(text);
});

test('toast duration is controlled by the theme and messages stay plain text',async({page})=>{
  await page.goto(baseURL);
  await page.evaluate(()=>{
    document.documentElement.style.setProperty('--toast-duration','500ms');
    showToast('<img src=x onerror="window.injected=true">','info');
  });
  await expect(page.locator('#toasts .ui-alert-info')).toContainText('<img');
  await expect(page.locator('#toasts img')).toHaveCount(0);
  expect(await page.evaluate(()=>window.injected)).toBeUndefined();
  await expect(page.locator('#toasts .ui-alert')).toHaveCount(0,{timeout:2000});
});

test('what opens in place keeps its state when the page is drawn again, and works by keyboard',async({page})=>{
  await page.goto(new URL('/settings/live-updates',baseURL).href);
  const sign=page.getByRole('button',{name:'Auto-refresh, help'}),help=page.locator('#auto-refresh-help');
  await expect(help).toBeHidden();
  await sign.click();
  await expect(sign).toHaveAttribute('aria-expanded','true');
  await expect(help).toBeVisible();
  // Live updates draw the same part again, closed as the server writes it.
  await page.evaluate(()=>{
    const row=document.getElementById('auto-refresh-help').parentElement,again=row.cloneNode(true);
    again.querySelector('.ui-opens').setAttribute('aria-expanded','false');again.querySelector('#auto-refresh-help').hidden=true;
    row.replaceWith(again);
  });
  await expect(sign).toHaveAttribute('aria-expanded','true');
  await expect(help).toBeVisible();
  await sign.press('Escape');
  await expect(help).toBeHidden();
  await expect(sign).toBeFocused();
  await sign.press('Enter');
  await expect(help).toBeVisible();
  await sign.press('Space');
  await expect(help).toBeHidden();
});

test('an entry the browser refuses opens its own help',async({page})=>{
  await page.goto(new URL('/settings/live-updates',baseURL).href);
  await page.evaluate(()=>{
    document.getElementById('auto-refresh-help').parentElement.insertAdjacentHTML('beforeend','<form><input id="auto-refresh" required><button>Send</button></form>');
  });
  await page.getByRole('button',{name:'Send'}).click();
  await expect(page.locator('#auto-refresh-help')).toBeVisible();
});

test('a refused request says what failed, and why in its place',async({page})=>{
  await page.goto(baseURL);
  await page.route('**/refused',route=>route.fulfill({status:403,contentType:'text/plain; charset=utf-8',body:'Only an owner may do this.\n'}));
  await page.evaluate(()=>{
    document.getElementById('main-content').insertAdjacentHTML('beforeend','<button id="refused" hx-post="/refused" hx-swap="none">Prune</button>');
    htmx.process(document.getElementById('refused'));
  });
  for(let i=0;i<2;i++)await page.locator('#refused').click();
  const notice=page.locator('#toasts .ui-alert-wrong');
  await expect(notice).toHaveCount(1);
  await expect(notice).not.toContainText('403');
  await notice.getByRole('button',{name:'Prune failed'}).click();
  await expect(notice.getByText('Brine refused it: Only an owner may do this.')).toBeVisible();
  await notice.getByRole('button',{name:'Close'}).click();
  await expect(notice).toHaveCount(0);
});
