"""Run from checkout after building the SDK. Synthetic file-managed Brine, no manager engine."""
import hashlib,http.cookiejar,json,os,pathlib,re,socket,subprocess,tempfile,time,urllib.parse,urllib.request


def main():
    os.umask(0o077)
    context = os.environ.get('BRINE_PROCEDURE_TEST_CONTEXT')
    if context != 'colima-paired-fc-docker':
        raise SystemExit('qualification requires the colima-paired-fc-docker disposable context')
    daemon = subprocess.check_output(['docker', '--context', context, 'info', '--format', '{{.Name}} {{.Architecture}}'], text=True).strip()
    if daemon != 'colima-paired-fc-docker aarch64':
        raise SystemExit('refusing unexpected qualification daemon')
    binary=pathlib.Path('bin/input-check/brine').absolute();binary.parent.mkdir(parents=True,exist_ok=True);subprocess.run(['go','build','-o',binary,'./cmd/brine'],check=True)
    with tempfile.TemporaryDirectory(dir=pathlib.Path.home(),prefix='.brine-input-') as d:
        root=pathlib.Path(d);data=root/'data';journal=root/'journal';journal.mkdir();subprocess.run(['python3','scripts/procedure_journal.py',journal,'init'],check=True)
        for name in ('media','other'):
            p=data/'stacks'/name;p.mkdir(parents=True);(p/'meta.json').write_text('{"entrypoint":"app.pkl"}')
        with socket.socket() as s:s.bind(('127.0.0.1',0));port=s.getsockname()[1]
        url=f'http://127.0.0.1:{port}';proc=subprocess.Popen([binary,'--data-dir',data,'--port',str(port),'--bind','127.0.0.1','--engine-socket',root/'absent.sock'],env={'HOME':d,'PATH':os.environ['PATH']},stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL)
        try:
            client=urllib.request.build_opener(urllib.request.ProxyHandler({}),urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
            for _ in range(100):
                try:client.open(url+'/api/health',timeout=1).close();break
                except OSError:time.sleep(.05)
            creds=json.loads((data/'credentials.json').read_text());client.open(url+'/login',urllib.parse.urlencode({'user':creds['user'],'password':creds['password']}).encode()).close();csrf=re.search(rb'name="csrf-token" content="([^"]+)"',client.open(url+'/settings/general').read())[1].decode()
            def manage(**body):return json.load(client.open(urllib.request.Request(url+'/settings/general',data=json.dumps(dict(current_password=creds['password'],**body)).encode(),headers={'X-CSRF-Token':csrf,'Content-Type':'application/json'})))
            grant=manage(action='create_key',scopes=['stacks:list'],ttl_days=1);key=root/'key';key.write_text(grant['token']);module=root/'reviewed.mjs';module.write_bytes(pathlib.Path('sdk/dist/index.js').read_bytes()+b'\nif(readProcedureStack().name!=="media" || Object.keys(globalThis.brineProcedureInput).sort().join()!=="stack,version" || JSON.stringify(process.env).includes("brk1_")) process.exit(9);\n');rev=hashlib.sha256(module.read_bytes()).hexdigest();args=['python3','scripts/run-offline-procedure.py','--context',context,'--sha256',rev,'--journal',journal,'--inventory-port',str(port),'--inventory-stack','media','--inventory-key-file',key,module]
            subprocess.run(args+['--run-id','sdk-input-1'],check=True);manage(action='revoke_key',key_id=grant['key']['id']);denied=subprocess.run(args+['--run-id','sdk-input-2'],capture_output=True);assert denied.returncode and b'inventory grant denied' in denied.stderr
            history=subprocess.check_output(['python3','scripts/procedure_journal.py',journal,'history']).splitlines();assert len(history)==1 and json.loads(history[0])['state']=='succeeded';print('PASS: real scoped acquisition, projected SDK guest read, revoked credential denied before second reservation')
        finally:proc.terminate();proc.wait(timeout=10)
if __name__=='__main__':main()
