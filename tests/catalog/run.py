#!/usr/bin/env python3
"""Really deploy every built-in catalog app through a Brine on one engine.

    python3 tests/catalog/run.py --docker-context NAME [app ...]

For each app: make the stack with the catalog's form, deploy it, wait until
every service is healthy, ask its port, stop and start it, take it down and up
again, check that what was in its volumes is still there, and remove it. It is
not part of the checks of a pull request: it pulls several GB of images.

It builds Brine from this checkout unless --image names one. Brine runs in a
container with the engine's socket, so use a disposable engine. What it makes
is named after the run and removed by name."""

import argparse
import base64
import http.cookiejar
import json
import os
import re
import secrets
import sys
import tempfile
import traceback
import urllib.parse
import urllib.request

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "e2e"))

from harness import BUSYBOX, Brine, Case, ensure, http_call, open_engine, page_text, redact, secret, wait_for  # noqa: E402

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
PASSWORD = secret("e2e-" + secrets.token_hex(12))

# What each app's form is given besides its defaults, the volumes it must have
# written to, and the path asked of its first port.
APPS = {
    "uptime-kuma": {"data": ["data"]},
    "miniflux": {"data": ["db"], "secrets": ["admin-password"], "signin": "miniflux"},
    "vaultwarden": {"data": ["data"], "path": "/alive"},
    "forgejo": {"data": ["data"], "ports": ["port", "ssh-port"]},
    "linkding": {"data": ["data"], "secrets": ["admin-password"], "signin": "linkding"},
    "mealie": {"data": ["data"]},
    "freshrss": {"data": ["data"]},
    "actual-budget": {"data": ["data"]},
    "paperless-ngx": {"data": ["data", "broker"], "secrets": ["admin-password"], "signin": "paperless"},
    "jellyfin": {"data": ["config"], "media": True},
    "n8n": {"data": ["data"], "values": {"cookie": "false"}},
    "homepage": {"data": ["config"], "hosts": True},
}


class CatalogBrine(Brine):
    """Brine with its data and secrets at the same path inside and outside, as
    stacks with secret files need."""

    def __init__(self, case, image, root):
        super().__init__(case, image)
        self.root = root

    def run_args(self):
        socket = "/var/run/docker.sock" if self.engine.kind == "docker" else "/run/podman/podman.sock"
        args = ["run", "-d", "--name", self.name, "-p", f"127.0.0.1:{self.port}:{self.port}",
                "-v", f"{self.engine.host_socket}:{socket}", "-v", f"{self.root}:{self.root}",
                "-e", "BRINE_AUTH_PASSWORD", "-e", "BRINE_API_TOKEN"]
        flags = ["--bind", "0.0.0.0", "--port", str(self.port), "--data-dir", f"{self.root}/data",
                 "--secrets-dir", f"{self.root}/secrets"]
        if self.engine.kind == "podman":
            args += ["--entrypoint", "brine"]
            flags += ["--engine", "podman", "--engine-socket", "unix://" + socket]
        return args + [self.image] + flags


def containers(engine, stack):
    return engine.lines("ps", "-a", "--filter", f"label=dill.stack={stack}", "--format", "{{.Names}}")


def volumes(engine, stack):
    return engine.lines("volume", "ls", "-q", "--filter", f"name={stack}_")


def note_leftovers(case, stack):
    """has the case remove whatever of the stack is still there"""
    for name in containers(case.engine, stack):
        case.note("container", name)
    for name in volumes(case.engine, stack):
        case.note("volume", name)
    # A stack's network has its name.
    if stack in case.engine.lines("network", "ls", "--format", "{{.Name}}"):
        case.note("network", stack)


def healthy(engine, stack):
    names = containers(engine, stack)
    states = [engine.run("inspect", n, "--format", "{{.State.Status}} {{if .State.Health}}{{.State.Health.Status}}{{end}}", check=False)
              for n in names]
    return names and all(s == "running healthy" for s in states)


def answers(port, path):
    status, body, _ = http_call("GET", f"http://127.0.0.1:{port}{path}", timeout=20)
    return 200 <= status < 400 and (status, len(body))


def signs_in(kind, port):
    base = f"http://127.0.0.1:{port}"
    if kind == "miniflux":
        basic = base64.b64encode(f"admin:{PASSWORD}".encode()).decode()
        return http_call("GET", base + "/v1/me", headers={"Authorization": "Basic " + basic})[0] == 200
    if kind == "paperless":
        return http_call("POST", base + "/api/token/", json.dumps({"username": "admin", "password": PASSWORD}).encode(),
                         {"Content-Type": "application/json"})[0] == 200
    jar = http.cookiejar.CookieJar()
    opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))
    page = http_call("GET", base + "/login/", opener=opener)[1]
    token = re.search(r'name="csrfmiddlewaretoken" value="([^"]+)"', page)
    ensure(token, "linkding's sign-in page", page_text(page)[:300])
    http_call("POST", base + "/login/", urllib.parse.urlencode(
        {"csrfmiddlewaretoken": token.group(1), "username": "admin", "password": PASSWORD}).encode(),
        {"Content-Type": "application/x-www-form-urlencoded", "Origin": base, "Referer": base + "/login/"}, opener)
    return any(c.name.endswith("sessionid") for c in jar)


def deploy(case, brine, app, spec, port, media):
    engine = case.engine
    stack = f"{case.short}-{app}"
    ports = spec.get("ports", ["port"])
    form = {"stack": stack}
    # The form's own defaults, as a browser would send them.
    page = brine.get(f"/web/catalog/brine/{app}")
    for name, value in re.findall(r'<input id="catalog-input-[^"]*" name="(input_[^"]+)" value="([^"]*)"', page):
        form[name] = value
    for name, options in re.findall(r'<select id="catalog-input-[^"]*" name="(input_[^"]+)"[^>]*>([\s\S]*?)</select>', page):
        chosen = re.search(r'<option(?: value="([^"]*)")? selected>([^<]*)', options)
        form[name] = (chosen.group(1) or chosen.group(2)) if chosen else ""
    for i, name in enumerate(ports):
        form["input_" + name] = str(port + i)
    for name in spec.get("secrets", []):
        form["input_" + name] = PASSWORD
    for name, value in spec.get("values", {}).items():
        form["input_" + name] = value
    if spec.get("media"):
        form["input_media"] = media
    if spec.get("hosts"):
        form["input_hosts"] = f"127.0.0.1:{port}"

    status, body, headers = brine.post(f"/web/catalog/brine/{app}", form)
    where = headers.get("HX-Redirect") if headers else None
    ensure(where == f"/stacks/{stack}/edit", "made the stack with every secret written", (status, where, page_text(body)[:600]))
    ensure(not containers(engine, stack), "choosing an app deployed nothing")

    def act(action, body=None):
        status, text = brine.api("POST", f"/api/stacks/{stack}/{action}", body, timeout=1800)
        last = [line for line in text.splitlines() if line.strip()][-8:]
        ensure(status == 200 and (not last or not last[-1].startswith("[brine:") or last[-1].startswith("[brine:done]")),
               f"{action} succeeded", (status, last))

    def check(when):
        wait_for(lambda: healthy(engine, stack), 420, f"every service of {app} to be healthy {when}", every=5)
        got = wait_for(lambda: answers(port, spec.get("path", "/")), 120, f"{app} to answer on {port} {when}", every=3)
        if "signin" in spec:
            wait_for(lambda: signs_in(spec["signin"], port), 60, f"the admin to sign in to {app} {when}", every=5)
        case.say(f"{when}: healthy, HTTP {got[0]} ({got[1]} bytes)" + (", admin signs in" if "signin" in spec else ""))

    def volume(name, script, write=False):
        full = f"{stack}_{name}"
        ensure(engine.run("volume", "inspect", full, check=False), f"the volume {full} exists")
        return engine.run("run", "--rm", "-v", f"{full}:/d{'' if write else ':ro'}", BUSYBOX, "sh", "-c", script)

    act("up")
    check("after the first deploy")
    for name in spec["data"]:
        # Valkey writes its file when it stops.
        if name != "broker":
            ensure(volume(name, "find /d -type f | head -1"), f"{app} wrote into the volume {name}")
        volume(name, "echo kept > /d/.brine-marker", write=True)

    def kept():
        for name in spec["data"]:
            ensure(volume(name, "cat /d/.brine-marker") == "kept", f"the volume {name} kept its data")
            ensure(volume(name, "find /d -type f ! -name .brine-marker | head -1"), f"the volume {name} holds the app's files")

    act("stop")
    ensure(not answers(port, spec.get("path", "/")), f"{app} no longer answers when stopped")
    act("start")
    check("after stop and start")
    kept()
    act("down")
    ensure(not containers(engine, stack), "down removed the containers")
    act("up")
    check("after down and up")
    kept()

    # Teardown keeps volumes, so they are then removed by name.
    act("teardown", {"confirm": stack})
    ensure(not containers(engine, stack), "teardown removed the containers")
    for name in volumes(engine, stack):
        engine.run("volume", "rm", name)
    ensure(not volumes(engine, stack), "the volumes are removed")
    status, text = brine.api("DELETE", f"/api/stacks/{stack}")
    ensure(status in (200, 204), "deleted the stack", (status, text))


def main(argv=None):
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("apps", nargs="*", metavar="app", help="default: all. One of: " + ", ".join(APPS))
    p.add_argument("--docker-context")
    p.add_argument("--podman-socket")
    p.add_argument("--image", help="Brine image under test, already on the engine (default: build this checkout)")
    p.add_argument("--port-base", type=int, default=23000)
    p.add_argument("--keep-images", action="store_true", help="keep the apps' images that the run pulled")
    args = p.parse_args(argv)
    unknown = [a for a in args.apps if a not in APPS]
    if unknown:
        p.error("no such app: " + ", ".join(unknown))

    engine = open_engine(args.docker_context, args.podman_socket)
    run_id = secrets.token_hex(3)
    images = lambda: set(engine.lines("images", "--format", "{{.Repository}}:{{.Tag}}"))
    before = images()
    # Only these are removed afterwards: others may pull while this runs.
    mine = set()
    for app in args.apps or list(APPS):
        with open(os.path.join(ROOT, "internal", "catalog", "apps", app, "compose.pkl")) as recipe:
            for ref in re.findall(r'image = "([^"]+)"', recipe.read()):
                mine.add(ref.removeprefix("docker.io/library/").removeprefix("docker.io/"))
    case = Case("catalog", engine, run_id, args.port_base, args)
    case.short = f"cat{run_id}"
    # Under /tmp, which the engine's host and Brine's container can both name.
    root = tempfile.mkdtemp(prefix=f"brine-catalog-{run_id}-", dir="/tmp")
    media = os.path.join(root, "media")
    os.makedirs(media)
    open(os.path.join(media, "note.txt"), "w").write("synthetic\n")
    os.chmod(root, 0o755)
    failed = []
    try:
        image = args.image
        if not image:
            image = case.note("image", f"localhost/brine-catalog:{run_id}")
            print("building Brine", flush=True)
            engine.run("build", "-q", "-t", image, ROOT, timeout=3600)
        engine.pull(BUSYBOX)
        brine = CatalogBrine(case, image, root)
        brine.start()
        for i, app in enumerate(args.apps or list(APPS)):
            print(f"== {app}", flush=True)
            each = Case(app, engine, run_id, args.port_base, args)
            each.short = case.short
            try:
                deploy(each, brine, app, APPS[app], args.port_base + 10 * (i + 1), media)
                result = "PASSED"
            except Exception as e:
                failed.append(app)
                result = "FAILED " + redact(str(e))
                each.say(traceback.format_exc())
                note_leftovers(each, f"{case.short}-{app}")
                each.say(each.diagnostics()[-6000:])
                print("\n".join(each.output), flush=True)
                each.output = []
            finally:
                note_leftovers(each, f"{case.short}-{app}")
                each.cleanup()
            print("\n".join(each.output), flush=True)
            print(f"{result.split()[0]} {app} {result[len(result.split()[0]):]}".rstrip(), flush=True)
    finally:
        # Brine wrote secret files as root; a container removes them.
        try:
            engine.run("run", "--rm", "-v", f"{root}:/t", BUSYBOX, "sh", "-c", "rm -rf /t/data /t/secrets /t/media")
            os.rmdir(root)
        except Exception as e:
            print("cleanup:", redact(str(e)))
        case.cleanup()
        if not args.keep_images:
            for ref in sorted(images() - before):
                if ref.removeprefix("docker.io/library/").removeprefix("docker.io/") in mine:
                    engine.run("rmi", ref, check=False)
        for line in case.output:
            print(line)
    print(f"{len(args.apps or APPS) - len(failed)} passed, {len(failed)} failed: {' '.join(failed)}")
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
