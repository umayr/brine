"""The lab's way into Brine: its API with the owner's token, and its pages with a
signed-in session, as a browser would use them. Standard library only."""

import html
import http.cookiejar
import json
import os
import re
import ssl
import time
import urllib.error
import urllib.parse
import urllib.request


def text_of(body):
    body = re.sub(r"<(script|style)[\s\S]*?</\1>", "", body)
    return html.unescape(re.sub(r"\s+", " ", re.sub(r"<[^>]+>", " ", body))).strip()


def wait_for(fn, what, seconds=120, every=1):
    end = time.monotonic() + seconds
    while True:
        got = fn()
        if got:
            return got
        if time.monotonic() >= end:
            raise SystemExit(f"demo: gave up after {seconds}s waiting for {what}")
        time.sleep(every)


class _Stay(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None


class Brine:
    def __init__(self, state):
        with open(os.path.join(state, "credentials.json")) as f:
            found = json.load(f)
        self.url, self.password, self.token = found["url"], found["password"], found["token"]
        self.jar = http.cookiejar.CookieJar()
        self.opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(self.jar))
        self.csrf = None

    def _send(self, opener, method, url, data=None, headers=None):
        request = urllib.request.Request(url, data=data, method=method, headers=headers or {})
        try:
            with opener.open(request, timeout=900) as r:
                return r.status, r.read().decode(errors="replace"), r.headers
        except urllib.error.HTTPError as e:
            return e.code, e.read().decode(errors="replace"), e.headers

    # -- the API, as the owner's token

    def api(self, method, path, body=None, token=None, ok=None):
        status, answer, _ = self._send(urllib.request.build_opener(), method, self.url + path,
                                       None if body is None else json.dumps(body).encode(),
                                       {"Authorization": "Bearer " + (token or self.token), "Content-Type": "application/json"})
        if ok and status not in ok:
            raise SystemExit(f"demo: {method} {path} answered {status}: {answer[:600]}")
        return status, answer

    # -- the pages, as a signed-in browser

    def login(self):
        self._send(self.opener, "POST", self.url + "/login",
                   urllib.parse.urlencode({"user": "admin", "password": self.password}).encode(),
                   {"Content-Type": "application/x-www-form-urlencoded", "Origin": self.url})
        self.csrf = self._csrf_of(self.get("/stacks"))

    def _csrf_of(self, body):
        found = (re.search(r'name="_csrf"[^>]*value="([^"]+)"', body) or re.search(r'csrf[^>]{0,40}content="([^"]+)"', body)
                 or re.search(r'X-CSRF-Token(?:&#34;|")\s*:\s*(?:&#34;|")([^"&]+)', body))
        if not found:
            raise SystemExit("demo: not signed in: " + text_of(body)[:300])
        return found.group(1)

    def get(self, path, headers=None):
        status, body, _ = self._send(self.opener, "GET", self.url + path, headers=headers)
        if status != 200:
            raise SystemExit(f"demo: GET {path} answered {status}: {text_of(body)[:400]}")
        return body

    def post(self, path, form=None, ok=(200, 204, 303), htmx=False):
        headers = {"Content-Type": "application/x-www-form-urlencoded", "Origin": self.url, "X-CSRF-Token": self.csrf}
        if htmx:
            headers["HX-Request"] = "true"
        data = urllib.parse.urlencode({"_csrf": self.csrf, **(form or {})} if isinstance(form, (dict, type(None)))
                                      else [("_csrf", self.csrf), *form], doseq=True)
        status, body, answered = self._send(self.opener, "POST", self.url + path, data.encode(), headers)
        if ok and status not in ok:
            raise SystemExit(f"demo: POST {path} answered {status}: {text_of(body)[:600]}")
        return status, body, answered

    def send_json(self, method, path, body=None, ok=(200, 201, 202, 204)):
        """as a page's script does: the session, its CSRF token and JSON"""
        headers = {"Content-Type": "application/json", "Origin": self.url, "X-CSRF-Token": self.csrf}
        status, answer, _ = self._send(self.opener, method, self.url + path,
                                       None if body is None else json.dumps(body).encode(), headers)
        if ok and status not in ok:
            raise SystemExit(f"demo: {method} {path} answered {status}: {text_of(answer)[:600]}")
        return json.loads(answer) if answer.lstrip().startswith(("{", "[")) else answer

    # -- another person, through the lab's sign-in provider

    def person(self, name):
        """a second Brine session of name, signed in as a person would"""
        other = Brine.__new__(Brine)
        other.url, other.token, other.password = self.url, None, None
        other.jar = http.cookiejar.CookieJar()
        other.opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(other.jar), _Stay())
        status, body, headers = other._send(other.opener, "GET", self.url + "/login/oidc")
        if status not in (302, 303):
            raise SystemExit(f"demo: sign-in through the provider did not start: {status} {text_of(body)[:300]}")
        # The provider is reached on this machine whatever its name says.
        ask = urllib.parse.urlsplit(headers["Location"])
        context = ssl._create_unverified_context()
        opener = urllib.request.build_opener(urllib.request.HTTPSHandler(context=context), _Stay())
        address = os.environ["LAB_ADDRESS"]
        status, _, headers = other._send(opener, "GET", f"https://{address}{ask.path}?{ask.query}&user={name}",
                                         headers={"Host": ask.netloc})
        other._send(other.opener, "GET", headers["Location"])
        return other

    def token_of_session(self):
        """the CSRF token, once the person has a role and can open a page"""
        self.csrf = self._csrf_of(self.get("/stacks"))
        return self
