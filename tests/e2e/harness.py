"""Drive a real Brine on a real engine: engine commands, Brine's HTTP API and
pages, and the stacks the cases deploy. Standard library only.

Everything made on an engine is noted on a Case before it is made, under a name
holding the run id, and Case.cleanup removes exactly that."""

import hashlib
import html
import http.cookiejar
import json
import os
import re
import secrets
import subprocess
import tempfile
import threading
import time
import urllib.error
import urllib.parse
import urllib.request

BUSYBOX = "docker.io/library/busybox:1.36"
DIND = "docker.io/library/docker:27-dind"
REGISTRY = "docker.io/library/registry:2"
FORBIDDEN_CONTEXTS = ("orbstack", "default")


class Failure(Exception):
    pass


class Skip(Exception):
    pass


class Refused(Exception):
    """the run was not started"""


def ensure(cond, what, detail=None):
    if not cond:
        raise Failure(what if detail is None else f"{what} :: {str(detail)[:1500]}")


def wait_for(fn, seconds, what, every=2):
    """fn's first true answer, or a Failure after seconds"""
    end = time.monotonic() + seconds
    while True:
        got = fn()
        if got:
            return got
        if time.monotonic() >= end:
            raise Failure(f"gave up after {seconds}s waiting for {what} :: {str(got)[:500]}")
        time.sleep(every)


# ---- logs never hold a token

_secrets = set()


def secret(value):
    _secrets.add(value)
    return value


def redact(text):
    for value in sorted(_secrets, key=len, reverse=True):
        text = text.replace(value, "***")
    text = re.sub(r"(BRINE_JOIN=|Bearer |--join[ =])[^\s\"']+", r"\1***", text)
    return re.sub(r'(name="_csrf"[^>]*value=")[^"]+', r"\1***", text)


# ---- engines


class Engine:
    """one container engine, reached only through an explicit context or socket"""

    def __init__(self, kind, argv, host_socket, runner=subprocess.run):
        self.kind, self.argv, self.host_socket, self.runner = kind, list(argv), host_socket, runner

    def call(self, *args, stdin=None, env=None, timeout=900):
        environ = {k: v for k, v in os.environ.items() if k not in ("DOCKER_HOST", "DOCKER_CONTEXT", "CONTAINER_HOST")}
        environ.update(env or {})
        kw = {"input": stdin} if stdin is not None else {"stdin": subprocess.DEVNULL}
        return self.runner(self.argv + list(args), capture_output=True, text=True, timeout=timeout, env=environ, **kw)

    def succeeds(self, *args):
        return self.call(*args).returncode == 0

    def run(self, *args, check=True, **kw):
        p = self.call(*args, **kw)
        if p.returncode and check:
            raise Failure(redact(f"{self.argv[0]} {' '.join(args)[:300]}: {(p.stdout + p.stderr)[-1500:]}"))
        # A refused question has no answer: never hand its error on as one.
        return p.stdout.strip() if p.returncode == 0 else ""

    def lines(self, *args):
        return [x for x in self.run(*args).splitlines() if x]

    def image_id(self, ref):
        return self.run("image", "inspect", ref, "--format", "{{.Id}}", check=False).replace("sha256:", "")

    def pull(self, ref):
        if not self.image_id(ref):
            self.run("pull", "-q", ref)

    def build(self, ref, dockerfile):
        """an image from a Dockerfile alone"""
        if self.kind == "docker":  # over stdin, which also reaches the second engine
            # Building over a tag deletes the image that had it where Docker uses
            # the containerd image store. Moving the tag keeps it, untagged.
            self.run("build", "-q", "-t", ref + "-built", "-", stdin=dockerfile)
            self.run("tag", ref + "-built", ref)
            self.run("rmi", ref + "-built")
            return
        with tempfile.TemporaryDirectory() as tmp:
            with open(os.path.join(tmp, "Dockerfile"), "w") as f:
                f.write(dockerfile)
            self.run("build", "-q", "-t", ref, tmp)

    def inside(self, container):
        """the second engine, running in a container of this one. A join command's
        secret reaches its client by name, on no command line"""
        return Engine("docker", self.argv + ["exec", "-i", "-e", "BRINE_JOIN", container, "docker", "-H", "unix:///dsock/docker.sock"],
                      "/dsock/docker.sock", self.runner)

    def copy_images(self, other, refs):
        with tempfile.TemporaryDirectory() as tmp:
            archive = os.path.join(tmp, "images.tar")
            self.run("save", "-o", archive, *refs)
            # A second Docker engine is reached through exec, so it reads stdin.
            argv = other.argv + (["load", "-i", archive] if other.kind == "podman" else ["load"])
            with open(archive, "rb") as f:
                p = subprocess.run(argv, stdin=f, capture_output=True, timeout=600)
            ensure(p.returncode == 0, "load images into the second engine", p.stderr[-500:])


def open_engine(docker_context=None, podman_socket=None, runner=subprocess.run):
    """the engine the caller named; there is no default"""
    if bool(docker_context) == bool(podman_socket):
        raise Refused("name the engine: exactly one of --docker-context NAME or --podman-socket unix:///path")
    if docker_context:
        if docker_context.strip().lower() in FORBIDDEN_CONTEXTS:
            raise Refused(f"the Docker context {docker_context!r} is refused: it may run live services")
        p = runner(["docker", "context", "inspect", docker_context, "--format", "{{.Endpoints.docker.Host}}"],
                   stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=60)
        if p.returncode:
            raise Refused(f"no Docker context {docker_context!r}")
        if "orbstack" in p.stdout.lower():
            raise Refused(f"the Docker context {docker_context!r} points at OrbStack, which is refused")
        return Engine("docker", ["docker", "--context", docker_context], "/var/run/docker.sock", runner)
    path = podman_socket[len("unix://"):] if podman_socket.startswith("unix://") else podman_socket
    if not path.startswith("/") or "orbstack" in path.lower() or path.endswith("docker.sock"):
        raise Refused("--podman-socket takes the absolute path of a Podman socket")
    return Engine("podman", ["podman", "--url", "unix://" + path], path, runner)


# ---- one case's things


class Case:
    def __init__(self, name, engine, run_id, port, options):
        self.name, self.engine, self.port, self.options = name, engine, port, options
        self.prefix = f"brine-e2e-{run_id}-{name}"
        self.short = f"e2e{run_id}-{name}"
        self.made = []  # (kind, name, engine)
        self.stacks = []
        self.brines = []
        self.output = []

    def say(self, *words):
        self.output.append(redact(" ".join(str(w) for w in words)))

    def note(self, kind, name, engine=None):
        item = (kind, name, engine or self.engine)
        if item not in self.made:
            self.made.append(item)
        return name

    def stack(self, brine, suffix="app", engine=None, **kw):
        s = Stack(self, brine, f"{self.short}-{suffix}", engine or self.engine, **kw)
        self.stacks.append(s)
        return s

    def cleanup(self):
        """remove what this case made, by name; a failure to remove is said, not hidden"""
        def remove(engine, *args):
            try:
                engine.run(*args)
            except Exception as e:  # keep removing the rest
                if not re.search(r"(?i)no such|not found|not known|does not exist", str(e)):
                    self.say("cleanup:", e)

        # Brine goes first, so that nothing deploys again behind the removals.
        for brine in self.brines:
            if ("container", brine.name, self.engine) in self.made:
                remove(self.engine, "rm", "-f", "-v", brine.name)
        for s in self.stacks:
            try:
                s.remove_from_engine(remove)
            except Exception as e:
                self.say("cleanup:", s.name, e)
        order = ["container", "volume", "network", "image", "image-id"]
        commands = {"container": ("rm", "-f", "-v"), "volume": ("volume", "rm"), "network": ("network", "rm"),
                    "image": ("rmi",), "image-id": ("rmi", "-f")}
        for kind, name, engine in sorted(reversed(self.made), key=lambda m: order.index(m[0])):
            remove(engine, *commands[kind], name)

    def diagnostics(self):
        """what the engine holds of this case, for the failure log"""
        out = []
        engines = {id(m[2]): m[2] for m in self.made}
        for engine in engines.values():
            try:
                rows = engine.lines("ps", "-a", "--format", "{{.Names}} {{.Status}} {{.Image}}")
                out.append("\n".join(r for r in rows if self.prefix in r or self.short in r))
            except Exception as e:
                out.append(f"ps: {e}")
        for kind, name, engine in self.made:
            if kind == "container":
                p = engine.runner(engine.argv + ["logs", "--tail", "400", name], capture_output=True, text=True, timeout=120)
                out.append(f"==== logs {name}\n{p.stdout}{p.stderr}")
        return redact("\n".join(out))


# ---- Brine


def http_call(method, url, data=None, headers=None, opener=None, timeout=600):
    req = urllib.request.Request(url, data=data, method=method, headers=headers or {})
    try:
        with (opener or urllib.request.build_opener()).open(req, timeout=timeout) as r:
            return r.status, r.read().decode(errors="replace"), r.headers
    except urllib.error.HTTPError as e:
        return e.code, e.read().decode(errors="replace"), e.headers
    except Exception as e:  # nothing answered; status 0 is never a success
        return 0, repr(e), {}


def page_text(body):
    body = re.sub(r"<(script|style)[\s\S]*?</\1>", "", body)
    return html.unescape(re.sub(r"\s+", " ", re.sub(r"<[^>]+>", " ", body))).strip()


def operation(status, body):
    """what one API operation answered. Only a plain success counts."""
    try:
        answer = json.loads(body)
        ensure(isinstance(answer, dict), "an answer that is no object", body[:300])
        answer.setdefault("outcome", "not-success")
        if status != 200:
            answer["outcome"] = "not-success"
    except ValueError:
        done = [x for x in body.splitlines() if x.startswith("[brine:")]
        ok = status == 200 and bool(done) and done[-1].startswith("[brine:done]")
        answer = {"outcome": "success" if ok else "not-success"}
    answer["status"] = status
    answer["raw"] = " | ".join(x for x in body.splitlines() if x.strip())[-1200:]
    found = re.search(r"request ([0-9a-f]{32})", body)
    answer["request"] = found.group(1) if found else None
    return answer


# What a review and an apply say when the host's agent did not answer in time.
NOT_READY = "This host is not ready to deploy yet"


def applied(status, body, sent, record=""):
    """what a reviewed apply answered. Only a request that was sent and whose
    record says it succeeded counts: the stream before it is only progress."""
    ok = status == 200 and sent == "sent" and re.match(r"done\b", record) is not None
    return {"outcome": "success" if ok else "not-success", "status": status, "sent": sent,
            "raw": " | ".join(body.strip().splitlines()[-6:] + [record])[-800:]}


class Brine:
    """one Brine server in a container, with its own data volume"""

    def __init__(self, case, image, agents=False):
        self.case, self.engine, self.image, self.agents = case, case.engine, image, agents
        self.name = case.prefix + "-brine"
        self.data = case.prefix + "-data"
        # The Docker agent reaches Brine by name over this.
        self.network = case.prefix + "-net" if agents and self.engine.kind == "docker" else None
        self.port = case.port
        self.base = f"http://127.0.0.1:{self.port}"
        self.password = secret("e2e-" + secrets.token_hex(16))
        self.token = secret("e2e-" + secrets.token_hex(16))
        self._opener = self._csrf = None
        self.by_host = True  # a release from before that addresses a stack by name alone
        case.brines.append(self)

    def run_args(self):
        engine_socket = "/var/run/docker.sock" if self.engine.kind == "docker" else "/run/podman/podman.sock"
        args = ["run", "-d", "--name", self.name, "--stop-timeout", "30", "-p", f"127.0.0.1:{self.port}:{self.port}",
                "-v", f"{self.engine.host_socket}:{engine_socket}", "-v", f"{self.data}:/data",
                "-e", "BRINE_AUTH_PASSWORD", "-e", "BRINE_API_TOKEN"]
        if self.network:
            args += ["--network", self.network]
        flags = ["--bind", "0.0.0.0", "--port", str(self.port)]
        if self.agents:
            flags += ["--agent-image", self.image]
        if self.engine.kind == "podman":
            args += ["--entrypoint", "brine"]
            flags = ["--data-dir", "/data", "--engine", "podman", "--engine-socket", "unix://" + engine_socket] + flags
        return args + [self.image] + flags

    def start(self):
        self.case.note("volume", self.data)
        if self.network:
            self.case.note("network", self.network)
            if not self.engine.run("network", "inspect", self.network, check=False):
                self.engine.run("network", "create", self.network)
        self.case.note("container", self.name)
        self.engine.run(*self.run_args(), env={"BRINE_AUTH_PASSWORD": self.password, "BRINE_API_TOKEN": self.token})
        self.healthy()

    def healthy(self):
        try:
            wait_for(lambda: self.api("GET", "/api/health", timeout=5)[0] == 200, 90, "Brine to answer")
        except Failure as e:
            # Asked inside its container, Brine tells a dead port from a dead Brine.
            if not self.engine.succeeds("exec", self.name, "brine", "healthcheck"):
                raise
            raise Failure(f"Brine answers inside its container but not on its published port: the engine's "
                          f"port forwarding is broken, not Brine ({e})") from None

    def kill(self):
        self.engine.run("kill", self.name)
        if self.engine.kind == "podman":
            # Podman cleans up after a kill on its own time. A start that runs
            # first keeps the old network, whose forwarder then exits: the
            # published port stays dead, above all on a rootless engine.
            wait_for(lambda: not self.engine.run("inspect", self.name, "--format", "{{.NetworkSettings.SandboxKey}}"),
                     90, "Podman to clean up the killed Brine", every=0.2)

    def resume(self):
        self.engine.run("start", self.name)
        self.healthy()
        self._opener = None  # sessions do not outlive the process

    def replace(self, image):
        """the same data folder under another build"""
        self.engine.run("stop", self.name)
        self.engine.run("rm", "-v", self.name)
        self.image, self._opener, self.by_host = image, None, True
        self.start()

    def exec(self, *args):
        return self.engine.run("exec", self.name, *args)

    def api(self, method, path, body=None, timeout=600):
        status, text, _ = http_call(method, self.base + path, None if body is None else json.dumps(body).encode(),
                                    {"Authorization": "Bearer " + self.token, "Content-Type": "application/json"}, timeout=timeout)
        return status, text

    def login(self):
        opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
        http_call("POST", self.base + "/login", urllib.parse.urlencode({"user": "admin", "password": self.password}).encode(),
                  {"Content-Type": "application/x-www-form-urlencoded", "Origin": self.base}, opener)
        body = http_call("GET", self.base + "/stacks", opener=opener)[1]
        found = (re.search(r'name="_csrf"[^>]*value="([^"]+)"', body) or re.search(r'csrf[^>]{0,40}content="([^"]+)"', body)
                 or re.search(r'X-CSRF-Token(?:&#34;|")\s*:\s*(?:&#34;|")([^"&]+)', body))
        ensure(found, "signed in and found the page's CSRF token", page_text(body)[:300])
        self._opener, self._csrf = opener, secret(found.group(1))

    def get(self, path):
        if not self._opener:
            self.login()
        status, body, _ = http_call("GET", self.base + path, opener=self._opener)
        ensure(status == 200, f"GET {path}", (status, page_text(body)[:300]))
        return body

    def post(self, path, form):
        if not self._opener:
            self.login()
        return http_call("POST", self.base + path, urllib.parse.urlencode(form, doseq=True).encode(),
                         {"Content-Type": "application/x-www-form-urlencoded", "Origin": self.base,
                          "X-CSRF-Token": self._csrf}, self._opener)


# ---- stacks

# The snapshot command: it fails or waits when a mode file in the stack's ctl
# volume says so.
SNAPSHOT_SCRIPT = r"""m=$(cat /ctl/$DILL_SNAPSHOT_OPERATION 2>/dev/null)
case $m in
  failpartial) echo PARTIAL > /data/value; exit 1;;
  slowpartial) echo PARTIAL > /data/value; sleep 30; echo ended >> /ctl/slow-ended; exit 1;;
esac
if [ $DILL_SNAPSHOT_OPERATION = save ]; then mkdir -p /bak/$DILL_SNAPSHOT_ID && cp -a /data/. /bak/$DILL_SNAPSHOT_ID/
else test -d /bak/$DILL_SNAPSHOT_ID && rm -f /data/* && cp -a /bak/$DILL_SNAPSHOT_ID/. /data/; fi
"""


def mount(volume, target=None):
    return f'["{target or "/" + volume}"] {{ volume = "{volume}" }}'


def recipe(name, engine_kind, image, snapshot=False, health=None, jobs="", pull="never", schema="dill.pkl"):
    data, ctl = mount("data"), mount("ctl")
    parts = []
    if isinstance(snapshot, str):  # a case's own block
        parts.append(snapshot)
    elif snapshot:
        parts.append(f'''snapshot {{
        image = "{BUSYBOX}"
        save {{ "sh"; "-c"; #"""
{SNAPSHOT_SCRIPT}"""# }}
        restore = save
        keep {{ count = 5 }}
        mounts {{ {data} {mount("bak")} {ctl} }}
      }}''')
    if health:
        test, timing = health
        parts.append(f'healthcheck {{ test {{ "sh"; "-c"; "{test}" }} startPeriod = null {timing} }}')
    extra = "\n      ".join(parts)
    return f'''amends "{schema}"

name = "{name}"
engine = "{engine_kind}"
volumes {{ ["data"] {{}} ["bak"] {{}} ["ctl"] {{}} }}
{jobs}
services {{
  ["app"] {{
    image = "{image}"
    pullPolicy = "{pull}"
    restart = "no"
    stopGracePeriod = 1.s
    mounts {{ {data} {ctl} }}
    {extra}
  }}
}}
'''


def app_dockerfile(label, version, writes=True, extra=""):
    """an app that notes each start, and seeds (v1) or migrates its data once"""
    script = ""
    if writes and version == 1:
        script = "[ -f /data/value ] || echo seed > /data/value; "
    elif writes:
        # The value comes last: Stack.seeded waits for it, and then all is written.
        script = f"[ -f /data/migrated-{version} ] || {{ touch /data/migrated-{version}; echo migrated-by-{version} > /data/value; }}; "
    command = f"echo v{version} >> /ctl/starts; {extra}{script}exec sleep 2147483647"
    return f'FROM {BUSYBOX}\nLABEL e2e="{label}-{version}"\nCMD {json.dumps(["sh", "-c", command])}\n'


class Stack:
    """one stack of one Brine, deployed on engine"""

    def __init__(self, case, brine, name, engine, snapshot=False):
        self.case, self.brine, self.name, self.engine, self.snapshot = case, brine, name, engine, snapshot
        self.image = f"localhost/{name}:current"
        self.images = {}  # version -> image id
        self.options = {}  # recipe options of the last put
        self.applied = None  # the answer to the last reviewed apply
        self.host = "local"

    @property
    def at(self):
        """the stack in an address: its host and name"""
        return f"{self.host}/{self.name}" if getattr(self.brine, "by_host", True) else self.name

    # -- images

    def build(self, version, ref=None, **kw):
        """build version under the stack's floating tag, or ref"""
        ref = ref or self.image
        self.case.note("image", ref, self.engine)
        self.engine.build(ref, app_dockerfile(self.name, version, **kw))
        self.images[version] = self.engine.image_id(ref)
        ensure(self.images[version], f"built image v{version}")
        # The tag moves on to the next version, so it is removed by ID as well.
        # The label makes the ID this stack's alone.
        self.case.note("image-id", self.images[version], self.engine)

    # -- Brine

    def recipe(self, **options):
        self.options = {"snapshot": self.snapshot, **options}
        image = self.options.pop("image", self.image)
        return recipe(self.name, self.engine.kind, image, **self.options)

    def create(self, dill_pkl, host=None, **options):
        status, body = self.brine.api("POST", "/api/stacks", {"name": self.name, "pkl_content": self.recipe(**options)})
        ensure(status == 201, "created the stack", (status, body))
        self.brine.by_host = self.brine.api("GET", f"/api/stacks/local/{self.name}")[0] == 200
        if dill_pkl:
            self.schema(dill_pkl)
        if host:
            status, body, _ = self.brine.post(f"/web/stacks/{self.at}/host", {"host": host})
            ensure(status in (200, 204), "gave the stack to the paired host", (status, page_text(body)[:300]))
            self.host = host

    def schema(self, dill_pkl):
        with open(dill_pkl) as f:
            status, body = self.brine.api("PUT", f"/api/stacks/{self.at}/files/dill.pkl", {"content": f.read()})
        ensure(status == 204, "added dill.pkl", (status, body))

    def put(self, **options):
        status, body = self.brine.api("PUT", f"/api/stacks/{self.at}", {"pkl_content": self.recipe(**options)})
        ensure(status == 200, "saved the stack's recipe", (status, body))

    def op(self, action="up", body=None):
        def answered():
            got = operation(*self.brine.api("POST", f"/api/stacks/{self.at}/{action}", body))
            # Brine says so when the host's agent has not yet said that it can
            # deploy, and that nothing started: ask again, as a person would.
            # The released Brine that upgrade starts from says not_deployable.
            # Neither may pass for the refusal a case expects.
            return None if re.search(r"\(host_not_(ready|deployable)", got["raw"]) else got
        return wait_for(answered, 90, f"the host of {self.name} to be ready to {action}")

    def ok(self, action="up", body=None):
        answer = self.op(action, body)
        ensure(answer["outcome"] == "success", f"{action} of {self.name} succeeded", (answer["status"], answer["raw"]))
        return answer

    def plan(self, **form):
        form.setdefault("action", "up")

        def answered():
            status, body, _ = self.brine.post(f"/web/stacks/{self.at}/host/plan", form)
            # As op does: nothing was sent, so ask again, as the page says to.
            return None if NOT_READY in page_text(body) else (status, body)
        status, body = wait_for(answered, 90, f"the host of {self.name} to be ready to review {form['action']}")
        found =re.search(r'name="request" value="([^"]+)"', body)
        return {"status": status, "html": body, "text": page_text(body), "request": found.group(1) if found else None}

    def apply(self, plan, confirm=True, **extra):
        ensure(plan["request"], "the review offers to apply", plan["text"][:600])
        form = {"request": plan["request"], **extra}
        if confirm:
            form["confirm"] = self.name
        def answered():
            status, body, headers = self.brine.post(f"/web/stacks/{self.at}/host/apply", form)
            sent = headers.get("X-Brine-Host-Apply") if headers else None
            self.applied = applied(status, body, sent, self.record(plan["request"]) if sent == "sent" else "")
            # As plan does. Brine says that nothing was sent, and the review is
            # still there to apply: only then is it asked again.
            return None if self.applied["sent"] == "not-sent" and NOT_READY in self.applied["raw"] else self.applied
        return wait_for(answered, 90, f"the host of {self.name} to be ready to apply")

    def record(self, request):
        """what the page shows of a request that was sent, once it has ended; it starts with the record's level, which is "done" only for one that succeeded"""
        def ended():
            body = self.brine.get(f"/web/stacks/{self.at}/host/status?request={request}")
            found = re.search(r'data-host-record="[^"]*" data-level="([^"]*)"(?:[^>]*? data-result="([^"]*)")?', body)
            ensure(found, "the page shows the request's record", page_text(body)[:300])
            level, result = found.groups()
            # The host has not ended it, or has not answered at all.
            if level == "running" or (level == "unknown" and result in (None, "running")):
                return None
            return f"{level} {page_text(body)}"
        return wait_for(ended, 90, f"the request of {self.name} to end")

    def review(self, confirm=True, extra=None, **form):
        return self.apply(self.plan(**form), confirm, **(extra or {}))

    def reviewed(self, confirm=True, extra=None, **form):
        """a reviewed apply that has to succeed: what follows it is not waited for otherwise"""
        answer = self.review(confirm, extra, **form)
        ensure(answer["outcome"] == "success", f"the reviewed apply of {self.name} succeeded", answer)
        return answer

    def refused(self, plan, what, confirm=True, **extra):
        """an apply that lacks a confirmation: nothing may be sent"""
        answer = self.apply(plan, confirm, **extra)
        ensure(answer["sent"] != "sent" and answer["outcome"] != "success", f"an apply without the {what} is not sent", answer)
        return answer

    def page(self):
        return self.brine.get(f"/stacks/{self.at}")

    def offers(self):
        body = self.page()
        return [x for x in ("retry", "safety", "accept") if f"data-unknown-{x}" in body]

    def history(self):
        return page_text(self.brine.get(f"/web/stacks/{self.at}/host/history"))

    def succeeded_in_history(self):
        return 'data-level="done"' in self.brine.get(f"/web/stacks/{self.at}/host/history")

    def snapshots(self):
        def answered():
            status, body = self.brine.api("GET", f"/api/stacks/{self.at}/snapshots")
            return None if re.search(r"\(host_not_(ready|deployable)", body) else (status, body)  # as op does
        status, body = wait_for(answered, 90, f"the host of {self.name} to be ready to list snapshots")
        ensure(status == 200, "listed the snapshots", (status, body))
        return json.loads(body)

    def restore(self, snapshot):
        return self.op("restore-data", {"service": "app", "snapshot": snapshot, "confirm": self.name})

    def teardown(self):
        return self.ok("teardown", {"confirm": self.name})

    def acknowledge(self):
        """acknowledge every request that offers it; there must be one"""
        def offered():
            body = self.brine.get(f"/web/stacks/{self.at}/host/history")
            return re.findall(r"""/host/acknowledge\?[^"]*" hx-vals='\{"request":"([^"]+)"\}""", body)
        for request in wait_for(offered, 30, "a request to acknowledge"):
            self.brine.post(f"/web/stacks/{self.at}/host/acknowledge", {"request": request})

    # -- what is really there

    def service(self):
        """'<state> <image id>' of the app container, or '' when there is none"""
        return self.engine.run("inspect", f"{self.name}_app", "--format", "{{.State.Status}} {{.Image}}", check=False).replace("sha256:", "")

    def on(self, version):
        return self.service() == f"running {self.images[version]}"

    def running(self):
        return self.service().startswith("running")

    def expect(self, version, seconds=60):
        try:
            wait_for(lambda: self.on(version), seconds, f"v{version} of {self.name} to run")
        except Failure as e:
            raise Failure(f"{e} (it is {self.service()!r}; last apply: {self.applied})") from None

    def in_volume(self, volume, script, write=False):
        name = f"{self.name}_{volume}"
        ensure(self.engine.run("volume", "inspect", name, check=False), f"the volume {name} exists")
        return self.engine.run("run", "--rm", "-v", f"{name}:/d{'' if write else ':ro'}", BUSYBOX, "sh", "-c", script)

    def checksums(self, volume="data", path="."):
        out = self.in_volume(volume, f"cd /d/{path} && find . -type f | sort | xargs -r sha256sum")
        # Nothing read is not the same as nothing changed.
        ensure(out, f"read files of {self.name}_{volume}")
        return out

    def value(self):
        return self.in_volume("data", "cat /d/value 2>/dev/null || true")

    def write(self, mark):
        self.in_volume("data", f"echo {mark} > /d/value; head -c 200000 /dev/urandom > /d/blob", write=True)

    def seeded(self, version=1):
        want = "seed" if version == 1 else f"migrated-by-{version}"
        wait_for(lambda: self.value() == want, 60, f"the data to read {want}")

    def starts(self):
        return len(self.in_volume("ctl", "cat /d/starts 2>/dev/null || true").splitlines())

    def mode(self, operation_, content=None):
        script = f"rm -f /d/{operation_}" if content is None else f"echo {content} > /d/{operation_}"
        self.in_volume("ctl", script, write=True)

    def containers(self):
        found = []
        for label in ("dill.stack", "dill.job-stack"):
            found += self.engine.lines("ps", "-aq", "--filter", f"label={label}={self.name}")
        return found

    def remove_from_engine(self, remove):
        for cid in self.containers():
            remove(self.engine, "rm", "-f", "-v", cid)
        for volume in ("data", "bak", "ctl"):
            remove(self.engine, "volume", "rm", f"{self.name}_{volume}")
        for mark in self.engine.lines("volume", "ls", "-q", "--filter", f"label=dill.move-mark={self.name}"):
            remove(self.engine, "volume", "rm", mark)
        for network in self.engine.lines("network", "ls", "--format", "{{.Name}}"):
            if network == self.name or network.startswith(self.name + "_"):  # Dill's is named as the stack
                remove(self.engine, "network", "rm", network)
        # Images Dill keeps for going back and snapshots are tagged by this hash.
        marker = f"/{hashlib.sha256(self.name.encode()).hexdigest()[:16]}/"
        for ref in self.engine.lines("images", "--format", "{{.Repository}}:{{.Tag}}"):
            if marker in ref:
                remove(self.engine, "rmi", ref)


# ---- a paired host: a second engine and its agent
#
# On Docker the second engine runs in a container (Docker-in-Docker) and the
# agent beside it, on Brine's engine. On Podman it is a second socket, rootless
# beside rootful or the other way round, and the agent runs on that engine, on
# the machine's own network, where it reaches Brine's published port.


class Paired:
    def __init__(self, case, brine):
        podman = case.engine.kind == "podman"
        if podman and not case.options.paired:
            raise Skip("the paired agent needs a second Podman engine: give --paired-podman-socket")
        self.case, self.brine, self.outer = case, brine, case.engine
        self.agent = case.prefix + "-agent"
        self.state = case.prefix + "-state"
        self.host = None
        if podman:
            self.engine = self.runner = case.options.paired
        else:
            self.dind = case.prefix + "-dind"
            self.dsock = case.prefix + "-dsock"
            self.runner = self.outer
            self.engine = self.outer.inside(self.dind)

    def need(self, image):
        """have image on the engine the agent runs on"""
        if self.runner is self.outer or self.runner.image_id(image):
            return
        if image != BUSYBOX:  # pulled base images stay, what the run built goes
            self.case.note("image", image, self.runner)
        self.outer.copy_images(self.runner, [image])

    def start(self):
        if self.runner is not self.outer:
            self.need(BUSYBOX)
            return
        self.outer.pull(DIND)
        self.case.note("volume", self.dsock)
        self.case.note("container", self.dind)
        self.outer.run("run", "-d", "--privileged", "--name", self.dind, "--network", self.brine.network,
                       "-e", "DOCKER_TLS_CERTDIR=", "-v", f"{self.dsock}:/dsock", DIND,
                       "dockerd", "-H", "unix:///dsock/docker.sock")
        wait_for(lambda: self.engine.run("info", "--format", "{{.ID}}", check=False), 90, "the second engine")
        self.outer.copy_images(self.engine, [BUSYBOX])

    def pair(self, image):
        address = "127.0.0.1" if self.outer.kind == "podman" else self.brine.name
        status, body, _ = self.brine.post("/hosts/join", {"name": self.case.short, "access": "deploy", "engine": self.outer.kind,
                                                         "brine_url": f"http://{address}:{self.brine.port}"})
        found = re.search(r"BRINE_JOIN=(\S+)", json.loads(body)["command"]) if status == 200 else None
        ensure(found, "got a join command", status)
        self.run_agent(image, secret(found.group(1)))

        def connected():
            hosts = re.findall(r'href="/hosts/([A-Za-z0-9_-]+)"', self.brine.get("/hosts"))
            return next((h for h in hosts if h != "local" and self.connected(h)), None)
        self.host = wait_for(connected, 90, "the paired host to connect")

    def run_agent(self, image, join=None):
        self.need(image)
        self.case.note("volume", self.state, self.runner)
        self.case.note("container", self.agent, self.runner)
        args = ["run", "-d", "--name", self.agent, "--stop-timeout", "30", "-v", f"{self.state}:/var/lib/brine-agent"]
        if self.outer.kind == "docker":
            flags = ["--engine-socket", "/dsock/docker.sock"]
            args += ["--no-healthcheck"] + (["--network", f"container:{self.dind}", "-v", f"{self.dsock}:/dsock"] if self.runner is self.outer
                                            else ["--network", "host", "-v", "/dsock:/dsock"])
        else:
            socket_path = self.runner.host_socket
            flags = ["--engine", "podman", "--engine-socket", socket_path]
            folder = os.path.dirname(socket_path)
            args += ["--no-healthcheck", "--security-opt", "label=disable", "--network", "host", "-v", f"{folder}:{folder}"]
        if join:
            args += ["-e", "BRINE_JOIN"]
        args += ["--entrypoint", "brine", image, "agent", "--state-dir", "/var/lib/brine-agent"] + flags
        self.runner.run(*args, env={"BRINE_JOIN": join} if join else None)

    def beside_its_stacks(self):
        """have the agent run on the engine it serves, as a real one does: it
        copies data with the image of its own container"""
        if self.runner is self.outer:
            self.runner = self.engine

    def connected(self, host=None):
        """The host's page has data-connected also while Brine has yet to read the host or is checking it, which data-host-state says"""
        body = self.brine.get(f"/hosts/{host or self.host}")
        tag = re.search(r'data-hosts-page="detail"[^>]*>', body)
        return bool(tag and re.search(r"\sdata-connected\b", tag.group(0)) and "data-refused=" not in tag.group(0)) and 'data-host-state="not used yet"' not in body

    def upgrade_agent(self, image):
        self.runner.run("rm", "-f", "-v", self.agent)
        self.run_agent(image)
        wait_for(self.connected, 90, "the upgraded agent to connect")


def in_background(fn):
    box = {}

    def call():
        try:
            box["result"] = fn()
        except Exception as e:  # reported by whoever joins
            box["error"] = e
    thread = threading.Thread(target=call, daemon=True)
    thread.start()
    return thread, box
