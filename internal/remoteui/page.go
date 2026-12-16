package remoteui

const pageHTML = `<div class="rmt"><header class="ui-head"><h1 class="ui-head-title">Remote hosts</h1></header><p class="rmt-lead">Read-only preview. Identity changes disable access. Logs and inspection metadata may contain secrets.</p>
<nav class="rmt-links" aria-label="Remote pages">{{if .BackToInventory}}<a class="ui-button ui-button-outline ui-button-sm" href="/remote/inventory?host={{.Host | urlquery}}">Back to inventory</a>{{end}}<a class="ui-button ui-button-outline ui-button-sm" href="/remote">All hosts</a><a class="ui-button ui-button-outline ui-button-sm" href="/remote/enrollment">Enroll or update a host</a><a class="ui-button ui-button-ghost ui-button-sm" href="/">Brine dashboard</a></nav>{{if .Error}}<p class="ui-notice ui-notice-err" role="alert">{{.Error}}</p>{{end}}{{if .Notice}}<p class="ui-notice ui-notice-info" role="status">{{.Notice}}</p>{{end}}
{{if not .Host}}<form class="rmt-form rmt-card" method="post" action="/remote/pair" autocomplete="off"><input type="hidden" name="_csrf" value="{{.CSRF}}"><div class="ui-field"><label class="rmt-label">Target ID <input class="ui-input" name="id" required></label></div><div class="ui-field"><label class="rmt-label">Private IP and port <input class="ui-input" name="address" required></label></div><div class="ui-field"><label class="rmt-label">Pairing bundle <textarea class="ui-textarea" name="bundle" required autocomplete="off"></textarea></label></div><div class="rmt-actions"><button class="ui-button ui-button-primary" type="submit">Pair HTTPS target</button></div></form>{{end}}
{{range .Hosts}}<section class="rmt-card rmt-host"><div class="rmt-host-head"><h2 class="ui-section-title">{{.Name}}</h2><span class="ui-badge ui-badge-{{.Tone}}">{{with .State}}{{.}}{{else}}Not reported{{end}}</span></div><p class="rmt-sub">Enrollment state: {{.State}}. Live availability is checked when inventory is opened.</p><div class="rmt-actions"><a class="ui-button ui-button-outline ui-button-sm" aria-label="Dill inventory on {{.Name}}, target {{.ID}}" href="/remote/inventory?host={{.ID | urlquery}}">Dill inventory</a>{{if .HTTPS}} <a class="ui-button ui-button-outline ui-button-sm" href="/remote/deployment?host={{.ID | urlquery}}">Deploy a project</a>{{end}}</div>{{if .HTTPS}}<form class="rmt-form rmt-danger" method="post" action="/remote/forget"><input type="hidden" name="_csrf" value="{{$.CSRF}}"><input type="hidden" name="id" value="{{.ID}}"><label class="rmt-check"><input class="ui-checkbox" type="checkbox" name="confirm" value="yes" required> Forget this target in Brine (does not revoke the host token)</label><button class="ui-button ui-button-outline ui-button-danger ui-button-sm">Forget</button></form>{{end}}</section>{{else}}{{if not .Host}}<p class="rmt-empty">No hosts available.</p>{{end}}{{end}}
{{if .Inventory}}<section class="rmt-section"><h2 class="ui-section-title">Dill-managed containers on <bdi>{{.Host}}</bdi></h2>
<p class="rmt-actions"><a class="ui-button ui-button-outline ui-button-sm" href="/remote/inventory?host={{.Host | urlquery}}">Refresh inventory</a></p>
{{if not .Error}}{{if .Containers}}<ul class="rmt-list">{{range .Containers}}<li>{{.Stack}} / {{.Service}} — {{.Name}} ({{.State}}; {{.Image}}) <span class="sr-only">Full container ID: {{.ID}}</span><code class="rmt-id" aria-hidden="true" title="Full container ID: {{.ID}}">{{.IDPrefix}}</code> <a class="ui-button ui-button-ghost ui-button-sm" aria-label="Inspect {{.Name}}, full container ID {{.ID}}" href="/remote/inspect?host={{$.Host | urlquery}}&amp;container={{.ID | urlquery}}">Inspect</a></li>{{end}}</ul>{{else}}<p class="rmt-empty">Verified inventory returned no Dill-managed containers.</p>{{end}}{{end}}</section>{{end}}
{{with .Inspection}}<section class="rmt-section"><h2 class="ui-section-title">Inspect <bdi>{{.Name}}</bdi></h2><p class="rmt-sub"><bdi>{{.Stack}}</bdi> / <bdi>{{.Service}}</bdi></p>
<p class="ui-notice ui-notice-warn">Inspection metadata, including commands, paths and health tests, may contain secrets. Logs and environment values may also contain secrets; do not share your screen.</p>
<dl class="rmt-dl"><dt>Full container ID</dt><dd><bdi>{{.ID}}</bdi></dd><dt>Image</dt><dd><bdi>{{.Image}}</bdi></dd><dt>Image ID</dt><dd><bdi>{{.ImageID}}</bdi></dd><dt>State</dt><dd><bdi>{{.State}}</bdi></dd><dt>Created</dt><dd>{{with .CreatedAt}}<bdi>{{.}}</bdi>{{else}}Unavailable{{end}}</dd><dt>Observed</dt><dd><bdi>{{.ObservedAt}}</bdi></dd><dt>User</dt><dd>{{with .User}}<bdi>{{.}}</bdi>{{else}}Unavailable{{end}}</dd></dl>
<details class="rmt-details"><summary>Command and environment names</summary><h3>Command arguments</h3><ul>{{range .Command}}<li><bdi>{{.}}</bdi></li>{{else}}<li>None reported.</li>{{end}}</ul><h3>Environment names only</h3><ul>{{range .EnvKeys}}<li><bdi>{{.}}</bdi></li>{{else}}<li>No environment names.</li>{{end}}</ul></details>
<details class="rmt-details"><summary>Ports, mounts and networks</summary><h3>Ports</h3><ul>{{range .Ports}}<li><bdi>{{.HostIP}}</bdi>:{{.HostPort}} → {{.ContainerPort}} / <bdi>{{.Protocol}}</bdi></li>{{else}}<li>None reported.</li>{{end}}</ul><h3>Mounts</h3><ul>{{range .Mounts}}<li><bdi>{{.Type}}</bdi>: <bdi>{{.Source}}</bdi> → <bdi>{{.Destination}}</bdi> ({{if .ReadOnly}}read-only{{else}}read-write{{end}})</li>{{else}}<li>None reported.</li>{{end}}</ul><h3>Networks</h3><ul>{{range .Networks}}<li><bdi>{{.}}</bdi></li>{{else}}<li>None reported.</li>{{end}}</ul></details>
<details class="rmt-details"><summary>Restart and health</summary><dl class="rmt-dl"><dt>Restart policy</dt><dd>{{with .RestartPolicy}}<bdi>{{.}}</bdi>{{else}}Unavailable{{end}}</dd><dt>Health status</dt><dd>{{with .Health.Status}}<bdi>{{.}}</bdi>{{else}}Unavailable{{end}}</dd></dl><h3>Health test arguments</h3><ul>{{range .Health.Test}}<li><bdi>{{.}}</bdi></li>{{else}}<li>None reported.</li>{{end}}</ul></details>
<section class="rmt-card" aria-labelledby="memory-heading"><h3 class="ui-section-title" id="memory-heading">Container memory snapshot</h3>
<button class="ui-button ui-button-outline ui-button-sm" type="button" id="memory-refresh" data-url="/remote/container-memory?host={{$.Host | urlquery}}&amp;container={{.ID | urlquery}}">Refresh memory</button>
<p class="rmt-sub" id="memory-status" aria-live="polite">Select Refresh memory to read the current usage.</p>
<dl class="rmt-dl" id="memory-sample" hidden><dt>Reported memory usage</dt><dd id="memory-value"></dd><dt>Observed by Docker</dt><dd><time id="memory-observed"></time></dd></dl></section>
<section class="rmt-card" aria-labelledby="metrics-heading"><h3 class="ui-section-title" id="metrics-heading">Container metrics snapshot</h3>
<button class="ui-button ui-button-outline ui-button-sm" type="button" id="metrics-refresh" data-url="/remote/container-metrics?host={{$.Host | urlquery}}&amp;container={{.ID | urlquery}}">Refresh metrics</button>
<p class="rmt-sub" id="metrics-status" aria-live="polite">Select Refresh metrics to take a snapshot.</p>
<dl class="rmt-dl" id="metrics-sample" hidden><dt>CPU (100% = one logical core)</dt><dd id="metrics-cpu"></dd><dt>Reported memory usage</dt><dd id="metrics-memory"></dd><dt>Network received (cumulative)</dt><dd id="metrics-rx"></dd><dt>Network sent (cumulative)</dt><dd id="metrics-tx"></dd><dt>Observed by Docker</dt><dd><time id="metrics-observed"></time></dd></dl></section>
<details class="rmt-details"><summary>Resources and security</summary><dl class="rmt-dl"><dt>Memory bytes</dt><dd>{{with .Resources.MemoryBytes}}{{.}}{{else}}Unavailable{{end}}</dd><dt>CPU nano</dt><dd>{{with .Resources.CPUNano}}{{.}}{{else}}Unavailable{{end}}</dd><dt>PID limit</dt><dd>{{with .Resources.PidsLimit}}{{.}}{{else}}Unavailable{{end}}</dd><dt>Privileged</dt><dd>{{with .Security.Privileged}}{{.}}{{else}}Unavailable{{end}}</dd><dt>Network mode</dt><dd>{{with .Security.NetworkMode}}<bdi>{{.}}</bdi>{{else}}Unavailable{{end}}</dd><dt>PID mode</dt><dd>{{with .Security.PIDMode}}<bdi>{{.}}</bdi>{{else}}Unavailable{{end}}</dd><dt>IPC mode</dt><dd>{{with .Security.IPCMode}}<bdi>{{.}}</bdi>{{else}}Unavailable{{end}}</dd></dl><h3>Added capabilities</h3><ul>{{range .Security.CapAdd}}<li><bdi>{{.}}</bdi></li>{{else}}<li>None reported.</li>{{end}}</ul></details>
<details class="rmt-details"><summary>Ownership labels</summary><dl class="rmt-dl">{{range $key, $value := .Labels}}<dt><bdi>{{$key}}</bdi></dt><dd><bdi>{{$value}}</bdi></dd>{{else}}<dt>Labels</dt><dd>None reported.</dd>{{end}}</dl></details>
{{if $.RevealEnabled}}<form class="rmt-form" method="post" action="/remote/reveal/review"><input type="hidden" name="_csrf" value="{{$.CSRF}}"><input type="hidden" name="host" value="{{$.Host}}"><input type="hidden" name="container" value="{{.ID}}"><button class="ui-button ui-button-outline ui-button-sm" type="submit">Review environment reveal</button></form>{{end}}
<div id="reveal" data-csrf="{{$.CSRF}}" data-host="{{$.Host}}" data-container="{{$.Container}}"></div><pre class="ui-raw rmt-values" id="values" hidden></pre><button class="ui-button ui-button-outline ui-button-sm" type="button" id="clear" hidden>Clear values</button>
<section class="rmt-card"><h3 class="ui-section-title">Logs</h3><div id="logs" class="rmt-actions"><label class="rmt-check"><input class="ui-checkbox" type="checkbox" id="follow"> Follow live logs (up to five minutes)</label><button class="ui-button ui-button-outline ui-button-sm" type="button" id="logs-button">Show last 100 log lines</button><button class="ui-button ui-button-ghost ui-button-sm" type="button" id="stop">Stop logs</button></div><pre class="ui-log rmt-log" id="log-output" aria-label="Container logs"></pre><p class="rmt-sub" id="status" role="status"></p></section></section>{{end}}</div>
<script>
(()=>{
 const form=document.getElementById('reveal'); if(!form)return;
 const values=document.getElementById('values'), logs=document.getElementById('log-output'), status=document.getElementById('status');
 const memoryButton=document.getElementById('memory-refresh'), memoryStatus=document.getElementById('memory-status');
 const memorySample=document.getElementById('memory-sample'), memoryValue=document.getElementById('memory-value'), memoryObserved=document.getElementById('memory-observed');
 let memoryRequest, memoryExpiry;
 function resetMemory(){clearTimeout(memoryExpiry);memorySample.hidden=true;memoryValue.textContent='';memoryObserved.textContent='';memoryObserved.removeAttribute('datetime')}
 memoryButton.addEventListener('click',async()=>{
  if(memoryRequest)return;
  const current=new AbortController();memoryRequest=current;memoryButton.disabled=true;
  resetMemory();memoryStatus.textContent='Reading memory usage';
  try{
   const response=await fetch(memoryButton.dataset.url,{cache:'no-store',redirect:'error',signal:current.signal});
   if(memoryRequest!==current)return;
   if(response.status===501){memoryStatus.textContent='This target does not support container memory snapshots.';return}
   if(!response.ok)throw Error();
   const sample=await response.json();
   if(memoryRequest!==current)return;
   if(!Number.isSafeInteger(sample.memoryUsageBytes)||sample.memoryUsageBytes<0||typeof sample.observedAt!=='string'||!Number.isFinite(Date.parse(sample.observedAt)))throw Error();
   memoryValue.textContent=sample.memoryUsageBytes+' bytes';
   memoryObserved.dateTime=sample.observedAt;memoryObserved.textContent=sample.observedAt;
   memorySample.hidden=false;memoryStatus.textContent='Snapshot received';
   memoryExpiry=setTimeout(()=>{memoryStatus.textContent='Stale snapshot — refresh for a new reading.'},10000);
  }catch(_){if(memoryRequest===current)memoryStatus.textContent='Container memory unavailable.'}
  finally{if(memoryRequest===current){memoryRequest=null;memoryButton.disabled=false}}
 });
 window.addEventListener('pagehide',()=>{
  const current=memoryRequest;memoryRequest=null;current?.abort();resetMemory();
  memoryButton.disabled=false;memoryStatus.textContent='Select Refresh memory to read the current usage.';
 });
 const metricsButton=document.getElementById('metrics-refresh'), metricsStatus=document.getElementById('metrics-status');
 const metricsSample=document.getElementById('metrics-sample'), metricsObserved=document.getElementById('metrics-observed');
 const metricValues=['cpu','memory','rx','tx'].map(key=>document.getElementById('metrics-'+key));
 let metricsRequest, metricsExpiry;
 function resetMetrics(){
  clearTimeout(metricsExpiry);metricsSample.hidden=true;
  for(const node of metricValues)node.textContent='';
  metricsObserved.textContent='';metricsObserved.removeAttribute('datetime');
 }
 metricsButton.addEventListener('click',async()=>{
  if(metricsRequest)return;
  const current=new AbortController();metricsRequest=current;metricsButton.disabled=true;
  resetMetrics();metricsStatus.textContent='Reading container metrics';
  try{
   const response=await fetch(metricsButton.dataset.url,{cache:'no-store',redirect:'error',signal:current.signal});
   if(metricsRequest!==current)return;
   if(response.status===501){metricsStatus.textContent='This target does not support container metrics snapshots.';return}
   if(!response.ok)throw Error();
   const sample=await response.json();
   if(metricsRequest!==current)return;
   const cpu=sample.cpuBasisPoints, bytes=[sample.memoryUsageBytes,sample.networkRxBytes,sample.networkTxBytes];
   if(cpu!==null&&(!Number.isSafeInteger(cpu)||cpu<0))throw Error();
   if(bytes.some(value=>value!==null&&(typeof value!=='string'||!/^(0|[1-9][0-9]{0,19})$/.test(value)||BigInt(value)>18446744073709551615n)))throw Error();
   if(typeof sample.observedAt!=='string'||!Number.isFinite(Date.parse(sample.observedAt)))throw Error();
   const basis=cpu===null?null:BigInt(cpu);
   metricValues[0].textContent=basis===null?'Unavailable':(basis/100n)+'.'+String(basis%100n).padStart(2,'0')+'%';
   bytes.forEach((value,i)=>{metricValues[i+1].textContent=value===null?'Unavailable':value+' bytes'});
   metricsObserved.dateTime=sample.observedAt;metricsObserved.textContent=sample.observedAt;
   metricsSample.hidden=false;
   metricsStatus.textContent=cpu===null&&bytes.every(value=>value===null)?'No metrics available in this snapshot.':'Snapshot received';
   metricsExpiry=setTimeout(()=>{metricsStatus.textContent='Stale snapshot — refresh for a new reading.'},10000);
  }catch(_){if(metricsRequest===current)metricsStatus.textContent='Container metrics unavailable.'}
  finally{if(metricsRequest===current){metricsRequest=null;metricsButton.disabled=false}}
 });
 window.addEventListener('pagehide',()=>{
  const current=metricsRequest;metricsRequest=null;current?.abort();resetMetrics();
  metricsButton.disabled=false;metricsStatus.textContent='Select Refresh metrics to take a snapshot.';
 });
 let timer, poll, controller, revealController, generation=0, displayUntil=0;
 function clear(){generation++;values.textContent='';clearTimeout(timer);clearTimeout(poll);if(revealController)revealController.abort()}
 async function session(){const started=performance.now();const r=await fetch('/remote/session',{cache:'no-store',redirect:'error',headers:{Accept:'application/json'}});if(!r.ok)throw Error();const d=await r.json();const ms=d.remainingMs-(performance.now()-started)-1000;if(!Number.isFinite(ms)||ms<=0)throw Error();return ms}
 async function monitor(g){try{const ms=await session();if(g!==generation)return;const remaining=Math.min(ms,displayUntil-performance.now());if(remaining<=0){clear();status.textContent='Values cleared';return}clearTimeout(timer);timer=setTimeout(()=>{clear();status.textContent='Session expired or display timed out; values cleared'},remaining);poll=setTimeout(()=>monitor(g),Math.min(remaining,2000))}catch(_){if(g===generation){clear();status.textContent='Session unavailable; values cleared'}}}
 document.getElementById('clear').onclick=clear;
 function stopLogs() {
  const current=controller;
  controller=null;
  if(current) current.abort();
  return !!current;
 }
 window.addEventListener('pagehide',()=>{clear();stopLogs();logs.textContent='';status.textContent=''});
 document.addEventListener('visibilitychange',()=>{if(document.hidden)clear()});
 document.getElementById('stop').onclick=()=>{
  if(stopLogs()) status.textContent='Logs stopped; stream incomplete';
 };
 document.getElementById('logs-button').addEventListener('click',async ()=>{
  stopLogs();
  const current=new AbortController();
  controller=current;
  logs.textContent='';
  status.textContent='Loading logs';
  try {
   const body=new URLSearchParams({_csrf:form.dataset.csrf,host:form.dataset.host,container:form.dataset.container});
   if(document.getElementById('follow').checked) body.set('follow','yes');
   const r=await fetch('/remote/logs',{method:'POST',body,cache:'no-store',redirect:'error',signal:current.signal});
   if(controller!==current) return;
   if(!r.ok){clear();throw Error()}
   const reader=r.body.getReader(), decoder=new TextDecoder(), logDecoder=new TextDecoder();
   let buffer='', terminal='';
   while(true) {
    const x=await reader.read();
    if(controller!==current) return;
    buffer+=decoder.decode(x.value||new Uint8Array(),{stream:!x.done});
    let i;
    while((i=buffer.indexOf('\n'))>=0) {
     const line=buffer.slice(0,i);
     buffer=buffer.slice(i+1);
     const event=JSON.parse(line);
     if(terminal) throw Error();
     if(event.type==='chunk') {
      const bytes=Uint8Array.from(atob(event.bytesBase64),c=>c.charCodeAt(0));
      logs.textContent+=logDecoder.decode(bytes,{stream:true});
     } else if(event.type==='end') {
      logs.textContent+=logDecoder.decode();
      terminal='Log stream ended: '+event.reason;
     } else if(event.type==='error') {
      terminal='Log stream incomplete: '+event.reason;
     } else if(event.type!=='heartbeat') throw Error();
    }
    if(x.done) break;
   }
   status.textContent=terminal&&!buffer ? terminal : 'Log stream incomplete: missing end';
  } catch(_) {
   if(controller===current) status.textContent='Logs unavailable or incomplete';
  } finally {
   current.abort();
   if(controller===current) controller=null;
  }
 });
})();
</script>`
