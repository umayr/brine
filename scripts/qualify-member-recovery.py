"""Local synthetic fixture. Run from the Brine checkout with playwright installed."""
import os, pathlib, re, socket, socketserver, ssl, subprocess, tempfile, threading, time, urllib.request

class Mail(socketserver.StreamRequestHandler):
    def handle(self):
        def reply(s): self.wfile.write(s.encode()+b'\r\n')
        self.connection.settimeout(5);reply('220 test fixture')
        while line:=self.rfile.readline(4096):
            if line.startswith(b'EHLO '):reply('250 fixture')
            elif line.startswith(b'MAIL FROM:'):reply('250 ok')
            elif line==b'RCPT TO:<reader@example.invalid>\r\n':reply('250 ok')
            elif line==b'DATA\r\n':
                reply('354 continue');parts=[]
                for _ in range(30):
                    line=self.rfile.readline(4096)
                    if line==b'.\r\n':break
                    parts.append(line)
                else:raise ValueError('invalid message')
                codes=re.findall(rb'^([\w-]{43})\r$',b''.join(parts),re.M);assert len(codes)==1
                self.server.count+=1;(self.server.root/f'mail-{self.server.count}').write_bytes(codes[0]);reply('250 queued')
            else:reply('550 not supported');break

def main():
    os.umask(0o077);root=pathlib.Path.cwd();binary=root/'bin/member-recovery/brine';binary.parent.mkdir(parents=True,exist_ok=True);subprocess.run(['go','build','-o',binary,'./cmd/brine'],check=True)
    with tempfile.TemporaryDirectory(prefix='.brine-mail-qualification-',dir=pathlib.Path.home()) as tmp:
        tmp=pathlib.Path(tmp);crt=tmp/'tls.pem';key=tmp/'tls.key';subprocess.run(['openssl','req','-x509','-newkey','rsa:2048','-nodes','-days','1','-subj','/CN=localhost','-addext','subjectAltName=IP:127.0.0.1','-keyout',key,'-out',crt],check=True,stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL)
        ctx=ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER);ctx.load_cert_chain(crt,key)
        with socketserver.TCPServer(('127.0.0.1',0),Mail) as mail:
            mail.socket=ctx.wrap_socket(mail.socket,server_side=True);mail.root=tmp;mail.count=0;threading.Thread(target=mail.serve_forever,daemon=True).start()
            with socket.socket() as sock:sock.bind(('127.0.0.1',0));port=sock.getsockname()[1]
            origin=f'http://127.0.0.1:{port}';env={'HOME':str(tmp),'PATH':os.environ['PATH'],'BRINE_RECOVERY_SMTP_CA_PEM':crt.read_text(),'BRINE_RECOVERY_SMTP_ADDR':f'127.0.0.1:{mail.server_address[1]}','BRINE_RECOVERY_SMTP_FROM':'brine@example.invalid'}
            proc=subprocess.Popen([binary,'--bind','127.0.0.1','--port',str(port),'--data-dir',tmp/'data','--engine-socket','unix://'+str(tmp/'absent.sock')],env=env,stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL)
            try:
                for _ in range(100):
                    if proc.poll() is not None:raise RuntimeError('Brine startup failed')
                    try:
                        with urllib.request.urlopen(origin+'/api/health',timeout=1) as r:break
                    except OSError:time.sleep(.05)
                subprocess.run(['node','scripts/check-member-recovery.cjs',origin,tmp],check=True,timeout=120);assert mail.count==2
            finally:proc.terminate();proc.wait(timeout=8);mail.shutdown()
if __name__=='__main__':main()
