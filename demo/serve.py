"""What the lab's Brine reaches that would otherwise be out on the internet, all
made up and on this machine only: git.example.com (the bare repository, over
smart HTTP), auth.example.com (a sign-in provider that believes whoever asks)
and ntfy.example.com (takes alerts and forgets them).

    serve.py ADDRESS STATE_DIR
"""

import base64
import json
import os
import secrets
import ssl
import subprocess
import sys
import threading
import time
import urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

ADDRESS, STATE = sys.argv[1], sys.argv[2]
ISSUER = "https://auth.example.com"
PEOPLE = {
    "maya": "maya@example.com",
    "jonas": "jonas@example.com",
    "sam": "sam@example.com",
}
codes, tokens = {}, {}


def b64(data):
    return base64.urlsafe_b64encode(data).rstrip(b"=").decode()


def openssl(*args, data=None):
    return subprocess.run(["openssl", *args], input=data, capture_output=True, check=True).stdout


KEY = os.path.join(STATE, "tls", "signing.key")
MODULUS = bytes.fromhex(openssl("rsa", "-in", KEY, "-noout", "-modulus").decode().strip().split("=")[1])


def signed(claims):
    head = b64(json.dumps({"alg": "RS256", "kid": "lab", "typ": "JWT"}).encode())
    body = head + "." + b64(json.dumps(claims).encode())
    return body + "." + b64(openssl("dgst", "-sha256", "-sign", KEY, data=body.encode()))


def claims(name, extra=None):
    return {"sub": "lab-" + name, "preferred_username": name, "name": name.title(),
            "email": PEOPLE[name], "email_verified": True, **(extra or {})}


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.0"

    def log_message(self, *args):
        pass

    def body(self):
        return self.rfile.read(int(self.headers.get("Content-Length") or 0))

    def send(self, status, data=b"", kind="application/json", headers=()):
        if not isinstance(data, bytes):
            data = json.dumps(data).encode()
        self.send_response(status)
        self.send_header("Content-Type", kind)
        self.send_header("Content-Length", str(len(data)))
        for name, value in headers:
            self.send_header(name, value)
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        self.handle_any()

    def do_POST(self):
        self.handle_any()

    def handle_any(self):
        host = (self.headers.get("Host") or "").split(":")[0]
        url = urllib.parse.urlsplit(self.path)
        if host == "ntfy.example.com":
            self.body()
            return self.send(200, {})
        if host == "git.example.com":
            return self.git(url)
        if host == "auth.example.com":
            return self.oidc(url)
        self.send(404)

    def git(self, url):
        env = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "GIT_PROJECT_ROOT": os.path.join(STATE, "git"),
               "GIT_HTTP_EXPORT_ALL": "1", "PATH_INFO": url.path, "QUERY_STRING": url.query,
               "REQUEST_METHOD": self.command, "CONTENT_TYPE": self.headers.get("Content-Type", ""),
               "CONTENT_LENGTH": self.headers.get("Content-Length", ""), "REMOTE_USER": "lab",
               "HTTP_CONTENT_ENCODING": self.headers.get("Content-Encoding", ""),
               "GIT_PROTOCOL": self.headers.get("Git-Protocol", "")}
        out = subprocess.run(["git", "http-backend"], input=self.body(), env=env, capture_output=True).stdout
        head, _, data = out.partition(b"\r\n\r\n")
        fields = [line.split(": ", 1) for line in head.decode().split("\r\n") if ": " in line]
        status = next((int(v.split()[0]) for n, v in fields if n == "Status"), 200)
        kind = next((v for n, v in fields if n == "Content-Type"), "text/plain")
        self.send(status, data, kind)

    def oidc(self, url):
        query = dict(urllib.parse.parse_qsl(url.query))
        if url.path == "/.well-known/openid-configuration":
            return self.send(200, {
                "issuer": ISSUER, "authorization_endpoint": ISSUER + "/authorize", "token_endpoint": ISSUER + "/token",
                "userinfo_endpoint": ISSUER + "/userinfo", "jwks_uri": ISSUER + "/keys",
                "response_types_supported": ["code"], "subject_types_supported": ["public"],
                "id_token_signing_alg_values_supported": ["RS256"], "code_challenge_methods_supported": ["S256"],
                "token_endpoint_auth_methods_supported": ["client_secret_basic", "client_secret_post"]})
        if url.path == "/keys":
            return self.send(200, {"keys": [{"kty": "RSA", "use": "sig", "alg": "RS256", "kid": "lab",
                                             "n": b64(MODULUS), "e": "AQAB"}]})
        if url.path == "/authorize":
            # The lab's script adds who signs in; nobody types anything here.
            name = query.get("user")
            if name not in PEOPLE:
                return self.send(400, {"error": "name a user"})
            code = secrets.token_urlsafe(24)
            codes[code] = (name, query.get("nonce", ""), query["client_id"])
            back = query["redirect_uri"] + "?" + urllib.parse.urlencode({"code": code, "state": query["state"]})
            return self.send(302, headers=[("Location", back)])
        if url.path == "/token":
            form = dict(urllib.parse.parse_qsl(self.body().decode()))
            if form.get("code") not in codes:
                return self.send(400, {"error": "invalid_grant"})
            name, nonce, client = codes.pop(form["code"])
            now = int(time.time())
            token = secrets.token_urlsafe(24)
            tokens[token] = name
            return self.send(200, {"access_token": token, "token_type": "Bearer", "expires_in": 300, "id_token": signed(
                claims(name, {"iss": ISSUER, "aud": client, "iat": now, "exp": now + 300, "auth_time": now, "nonce": nonce}))})
        if url.path == "/userinfo":
            name = tokens.get((self.headers.get("Authorization") or "").removeprefix("Bearer "))
            return self.send(200, claims(name)) if name else self.send(401)
        self.send(404)


def serve(port, tls):
    server = ThreadingHTTPServer((ADDRESS, port), Handler)
    if tls:
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.load_cert_chain(os.path.join(STATE, "tls", "server.crt"), os.path.join(STATE, "tls", "server.key"))
        server.socket = context.wrap_socket(server.socket, server_side=True)
    server.serve_forever()


threading.Thread(target=serve, args=(80, False), daemon=True).start()
serve(443, True)
