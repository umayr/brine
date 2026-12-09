"""Owner browser -> production manager -> dedicated runner -> correlated history."""
import contextlib, hashlib, json, os, pathlib, socket, subprocess, tempfile, time, urllib.request, sys

@contextlib.contextmanager
def child(args, **kwargs):
    proc = subprocess.Popen(args, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, **kwargs)
    try: yield proc
    finally:
        proc.terminate(); proc.wait(timeout=10)

def main():
    sdk_check=sys.argv[1:]==['--sdk-input']
    if sys.argv[1:] and not sdk_check: raise ValueError('unknown qualification mode')
    engine = os.environ.get('BRINE_PROCEDURE_TEST_CONTEXT')
    if engine != 'colima-paired-fc-docker':
        raise ValueError('qualification requires the colima-paired-fc-docker disposable context')
    daemon = subprocess.check_output(['docker', '--context', engine, 'info', '--format', '{{.Name}} {{.Architecture}}'], text=True).strip()
    if daemon != 'colima-paired-fc-docker aarch64':
        raise ValueError('refusing unexpected qualification daemon')
    os.umask(0o077); binary = pathlib.Path('bin/procedure-browser/brine').absolute(); binary.parent.mkdir(parents=True, exist_ok=True)
    subprocess.run(['go','build','-o',binary,'./cmd/brine'],check=True)
    with tempfile.TemporaryDirectory(dir=pathlib.Path.home(),prefix='.brine-p-') as temp:
        root=pathlib.Path(temp); data=root/'data'; data.mkdir(); key=root/'key';key.write_bytes(os.urandom(32)); journal=root/'journal'; journal.mkdir()
        module=root/'reviewed.mjs';module.write_bytes(b'if(process.getuid()!==65534)process.exit(7);\n'); endpoint=root/'runner.sock'
        if sdk_check:
            for name in ('media','other'):
                folder=data/'stacks'/name;folder.mkdir(parents=True);(folder/'meta.json').write_text('{"entrypoint":"app.pkl"}')
            module.write_bytes(pathlib.Path('sdk/dist/index.js').read_bytes()+b'\nif(readProcedureStack().name!=="media" || process.getuid()!==65534)process.exit(9);\n')
        revision=hashlib.sha256(module.read_bytes()).hexdigest()
        subprocess.run(['python3','scripts/procedure_journal.py',journal,'init'],check=True)
        env={'HOME':temp,'PATH':os.environ['PATH']};args=[binary,'--data-dir',data,'--webhooks-enabled','--webhooks-key-file',key,'--webhooks-dir',data/'hooks']
        subprocess.run(args+['--init-webhooks'],env=env,check=True,stdout=subprocess.DEVNULL)
        with socket.socket() as listener: listener.bind(('127.0.0.1',0)); port=listener.getsockname()[1]
        origin=f'http://127.0.0.1:{port}'
        grant=['--inventory-port',str(port),'--inventory-stack','media','--inventory-key-file',root/'reader'] if sdk_check else []
        with child(['python3','scripts/serve-offline-procedure.py','--context',engine,'--socket',endpoint,'--module',module,'--sha256',revision,'--journal',journal]+grant) as runner, child(args+['--bind','127.0.0.1','--port',str(port),'--engine-socket','unix://'+str(root/'absent.sock'),'--procedure-socket',endpoint,'--procedure-revision',revision],env=env) as manager:
            for _ in range(100):
                if manager.poll() is not None or runner.poll() is not None: raise RuntimeError('fixture startup failed')
                try:
                    with urllib.request.urlopen(origin+'/api/health',timeout=1):
                        if endpoint.exists(): break
                except OSError: pass
                time.sleep(.05)
            else: raise RuntimeError('fixture not ready')
            def browser(mode):
                return subprocess.run(['node','scripts/check-procedure-browser.cjs',origin,temp,revision,mode],stdout=subprocess.PIPE,check=True,timeout=150,text=True).stdout.strip()
            result=browser('issue' if sdk_check else 'plain')
            if sdk_check: browser('revoke')
            history=subprocess.check_output(['python3','scripts/procedure_journal.py',journal,'history'],text=True).splitlines()
            rows=[json.loads(line) for line in history]
            if len(rows)!=1 or (rows[0]['id'],rows[0]['revision'],rows[0]['state']) != (result,revision,'succeeded'): raise RuntimeError('browser/runner receipt mismatch')
            if sdk_check: print('PASS: scheduled SDK read, revoked grant shown as rejected, no second runner reservation')
            print('PASS: owner browser scheduled pinned revision, observed completed/succeeded and matching unique runner receipt, deleted grant.')
if __name__=='__main__': main()
