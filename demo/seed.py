"""Fill the lab through Brine's API and pages: hosts, stacks and their history.
demo/up.sh runs it once, against the Brine it just started."""

import json
import os
import re
import subprocess
import sys

from brine import Brine, text_of, wait_for

demo = os.path.dirname(os.path.abspath(__file__))
b = Brine(sys.argv[1])
b.login()


def say(what):
    print("  " + what, flush=True)


def run(*command, stdin=None):
    subprocess.run(command, check=True, input=stdin, text=True, stdout=subprocess.DEVNULL)


def read(*path):
    """a recipe from the copy that up.sh pins to the version in site.json"""
    with open(os.path.join(sys.argv[1], *path)) as f:
        return f.read()


# ---- hosts


def pair():
    """pi is a Docker engine of its own, inside the rootful Podman so that nas does
    not see it, with an agent beside it on the machine's network"""
    say("Brine's own host is nas; pair pi, a second engine and its agent")
    b.post("/hosts/local/name", {"name": "nas"})
    run("sudo", "mkdir", "-p", "/var/lib/brine-agent")
    # Docker drops what it does not forward itself, which includes Podman's network.
    for flag in ("-s", "-d"):
        run("sudo", "iptables", "-I", "DOCKER-USER", flag, "10.88.0.0/16", "-j", "ACCEPT")
    run("sudo", "podman", "run", "-d", "--name", "pi-engine", "--hostname", "pi", "--label", "brine.demo=1", "--privileged",
        "--restart", "always", "-v", "brine-pi-socket:/dsock", "-v", "/var/lib/brine-agent:/var/lib/brine-agent",
        "-e", "DOCKER_TLS_CERTDIR=", "docker.io/library/docker:29.10.2-dind", "dockerd", "-H", "unix:///dsock/docker.sock")
    engine = ["sudo", "podman", "exec", "-i", "pi-engine", "docker", "-H", "unix:///dsock/docker.sock"]
    wait_for(lambda: subprocess.run([*engine, "info"], capture_output=True).returncode == 0, "pi's engine")
    _, body, _ = b.post("/hosts/join", {"name": "pi", "access": "deploy", "console": "1", "self_upgrade": "1",
                                        "engine": "docker", "brine_url": "http://127.0.0.1:8080"})
    command = json.loads(body)["command"]
    # The join command as it is, but run by Podman, on the other engine's socket.
    for old, new in [(" docker run ", " podman run --network host "),
                     ("-v /var/run/docker.sock:/var/run/docker.sock", "-v brine-pi-socket:/dsock"),
                     (" agent ", " agent --engine-socket /dsock/docker.sock ")]:
        assert old in command, old
        command = command.replace(old, new)
    run("sudo", "sh", "-s", stdin=command)
    # Moving a stack copies its data with Brine's image, which pi's engine needs.
    image = subprocess.run(["docker", "inspect", "brine", "--format", "{{.Config.Image}}"], capture_output=True, text=True, check=True).stdout.strip()
    run(*engine, "pull", "-q", image)


def answer(method, path, body=None):
    """one API call, asked again while the host is not ready for it"""
    def once():
        status, text = b.api(method, path, body)
        return None if "(host_not_ready" in text or "(host_not_deployable" in text else (status, text)
    return wait_for(once, f"the host to be ready for {path}")


def stack(host, name, *files):
    folder = ("stacks", "nas" if host == "local" else host, name)
    wait_for(lambda: b.api("POST", "/api/stacks", {"name": name, "host": host, "pkl_content": read(*folder, "compose.pkl")})[0] == 201,
             f"{name} to be made", 60)
    for file in files:
        b.api("PUT", f"/api/stacks/{host}/{name}/files/{file}", {"content": read(*folder, file)}, ok=(200, 204))


def save(host, name, content, file="compose.pkl"):
    b.api("PUT", f"/api/stacks/{host}/{name}/files/{file}", {"content": content}, ok=(200, 204))


def change(host, name, *pairs):
    """edit the stack's recipe: each pair replaces the first text with the second"""
    text = b.api("GET", f"/api/stacks/{host}/{name}/files/compose.pkl", ok=(200,))[1]
    text = json.loads(text)["content"] if text.startswith("{") else text
    for old, new in pairs:
        if old not in text:
            raise SystemExit(f"demo: {old!r} is not in {name}")
        text = text.replace(old, new, 1)
    save(host, name, text)


def secret(host, name, key, value):
    """type a secret's value, as on the stack's Variables tab"""
    panel = b.get(f"/web/stacks/{host}/{name}/managed-secrets")
    revision = re.search(r'name="revision" value="([^"]*)"', panel).group(1)
    b.post(f"/stacks/{host}/{name}/managed-secrets/typed",
           {"revision": revision, "name": key, "action": "save", "value": value}, htmx=True)


def plan(host, name, **body):
    """a saved review, waiting on the stack's page"""
    status, text = answer("POST", f"/api/stacks/{host}/{name}/plan", body or None)
    if status != 200:
        raise SystemExit(f"demo: the plan of {name}: {status} {text[:600]}")
    return json.loads(text)


def variable(host, name, key, value):
    b.post(f"/stacks/{host}/{name}/variables", {"name": key, "value": value, "action": "save"})


def deploy(host, name, expect="done", **body):
    say(f"deploy {name}" + ("" if expect == "done" else ", which fails"))
    status, text = answer("POST", f"/api/stacks/{host}/{name}/up", body or None)
    if f"[brine:{expect}]" not in text:
        raise SystemExit(f"demo: {name} did not end {expect}: {status}\n{text[-2000:]}")


pair()


# ---- stacks

say("make the stacks")
stack("local", "media")
stack("local", "rss")
stack("local", "git")
stack("local", "monitoring", "prometheus.yml")
stack("local", "photos")
stack("local", "files")
stack("local", "passwords")
stack("pi", "dns")
stack("pi", "status")
stack("pi", "ddns")
secret("local", "rss", "db-password", "made-up-database-password")
secret("local", "rss", "admin-password", "made-up-admin-password")
secret("local", "git", "db-password", "made-up-database-password")
variable("local", "media", "TZ", "Europe/Berlin")
variable("local", "media", "MUSIC_SCAN", "@every 1h")
variable("local", "rss", "ADMIN_USERNAME", "maya")
variable("local", "rss", "POLLING_MINUTES", "30")


# ---- first deploys

# An older image under the tag of the newer one, so that an update is waiting.
run("docker", "pull", "-q", "docker.io/vaultwarden/server:1.37.5-alpine")
run("docker", "tag", "vaultwarden/server:1.37.5-alpine", "vaultwarden/server:1.38.0-alpine")

change("local", "media", ("navidrome:0.65.0", "navidrome:0.64.2"))
for name in ("media", "rss", "git", "monitoring", "photos", "files", "passwords"):
    deploy("local", name)
for name in ("dns", "status", "ddns"):
    deploy("pi", name)

# ---- a few more deploys

change("local", "media", ("navidrome:0.64.2", "navidrome:0.65.0"))
deploy("local", "media")
# A newer database image: its data is saved first.
change("local", "rss", ("postgres:17.11-alpine", "postgres:17.12-alpine"), ("postgres:17.11-alpine", "postgres:17.12-alpine"))
deploy("local", "rss")
change("local", "rss", ('["POLLING_FREQUENCY"]', '["CLEANUP_ARCHIVE_UNREAD_DAYS"] = "90"\n      ["POLLING_FREQUENCY"]'))
deploy("local", "rss")
change("local", "git", ('["FORGEJO__security__INSTALL_LOCK"] = "true"',
                        '["FORGEJO__security__INSTALL_LOCK"] = "true"\n      ["FORGEJO__service__DISABLE_REGISTRATION"] = "true"'))
deploy("local", "git")

# Grafana is pointed at a database that is not there: the deploy fails, and the
# old containers are put back.
monitoring = read("stacks", "nas", "monitoring", "compose.pkl")
change("local", "monitoring", ('["GF_SERVER_ROOT_URL"]', '["GF_DATABASE_TYPE"] = "postgres"\n      ["GF_DATABASE_HOST"] = "db.example.com:5432"\n      ["GF_SERVER_ROOT_URL"]'))
deploy("local", "monitoring", expect="error", rollback=True)
save("local", "monitoring", monitoring.replace("retention.time=30d", "retention.time=60d"))
deploy("local", "monitoring")


# ---- jobs and backups

say("save the data of rss, as its schedule would")
saving = json.loads(answer("POST", "/api/stacks/local/rss/backup")[1])["request_id"]
saved = wait_for(lambda: (lambda r: r.get("state") == "ended" and r)(json.loads(
    b.api("GET", "/api/stacks/local/rss/requests/" + saving, ok=(200,))[1])), "the backup to end")
if saved.get("outcome") != "success":
    raise SystemExit(f"demo: the save did not succeed: {saved}")
# The save started the database again, and a job wants it healthy.
wait_for(lambda: subprocess.run(["docker", "inspect", "-f", "{{.State.Health.Status}}", "rss_db"],
                                capture_output=True, text=True).stdout.strip() == "healthy", "the database after its save")


def job_ended(name):
    jobs = json.loads(b.api("GET", "/api/stacks/local/rss/jobs", ok=(200,))[1])["jobs"]
    return next((job["last"]["state"] for job in jobs if job["name"] == name and job.get("last")), None)


for name in ("backup", "tidy"):
    answer("POST", "/api/stacks/local/rss/job", {"job": name})
    if wait_for(lambda: job_ended(name), "the job to end") != "succeeded":
        raise SystemExit(f"demo: the job {name} did not succeed")


# ---- the stacks of a Git repository

say("connect the repository and deploy its stacks")
repository = b.send_json("POST", "/api/repositories", {"url": "https://git.example.com/home/homelab.git", "branch": "main"})
b.send_json("POST", f"/api/repositories/{repository['id']}/stacks",
            {"stacks": [{"folder": "notes", "name": "notes", "host": ""}, {"folder": "home", "name": "home", "host": ""}]})
deploy("local", "notes")
deploy("local", "home")
# An owner lets Brine push to it: an edit of its stacks waits for a review and becomes one commit.
b.post("/web/repositories/homelab/changes", [("allow_changes", "on")], htmx=True)

say("ask the registries what is newer")
for host, names in (("local", "media rss git monitoring photos files passwords notes home"), ("pi", "dns status ddns")):
    for name in names.split():
        answer("POST", f"/api/stacks/{host}/{name}/updates")


# ---- containers that Brine does not manage

say("start apps with Compose, for Bring in")
for name in ("linkding", "wiki", "sync"):
    run("docker", "compose", "-p", name, "-f", os.path.join(demo, "unmanaged", name + ".yml"), "up", "-d", "--quiet-pull")
b.api("POST", "/api/stacks", {"name": "linkding", "compose": {"host": "local", "project": "linkding"}}, ok=(201,))


# ---- groups, routines, schedules, alerts

say("groups, a routine, a schedule, a trigger and an alert destination")
for name, note, stacks in [
        ("media", "Films, music and photos", ["local/media", "local/photos"]),
        ("apps", "What the family opens", ["local/home", "local/files", "local/notes", "local/passwords"]),
        ("network", "Keeps the house online", ["pi/dns", "pi/status", "local/monitoring"])]:
    b.send_json("POST", "/api/groups", {"name": name, "note": note, "stacks": stacks})
evening = b.send_json("POST", "/api/routines", {"name": "Restart the apps", "steps": [
    {"action": "restart", "on": ["local/home", "local/files", "local/notes"], "on_failure": "stop"}]})
routine = evening["id"]
routine_run = b.send_json("POST", f"/api/routines/{routine}/plan")["run"]


def routine_state():
    found = b.send_json("GET", f"/api/routines/{routine}")
    return next(r for r in found["runs"] if r["id"] == routine_run)["state"]


wait_for(lambda: routine_state() == "planned", "the routine to be planned")
b.send_json("POST", f"/api/routines/{routine}/start", {"run": routine_run})
wait_for(lambda: routine_state() not in ("running", "planning"), "the routine to end", 300)

# The picture of a run that waits starts this one itself.
b.send_json("POST", "/api/routines", {"name": "Restart the media", "steps": [
    {"action": "restart", "on": ["local/photos", "local/media", "local/home"], "on_failure": "ask"}]})

options = b.send_json("GET", "/api/webhooks")["options"]


def trigger(name, stack, action, at=None):
    found = next(o for o in options if o["stack_name"] in (stack, "local/" + stack, "nas/" + stack))
    value = {"name": name, "stack_id": found["stack_id"], "target_id": found["target_id"], "action": action,
             "requests_per_minute": 10, "no_end_date": True, "enabled": True}
    if at:
        value["schedule"] = {"at": at, "zone": "Europe/Berlin"}
    b.send_json("POST", "/api/webhooks/triggers", value)


trigger("Update the reader from CI", "rss", "update")
trigger("Restart files every night", "files", "restart", "04:30")

# The reader takes patches and minor versions by itself, at the weekend and three days after they were first seen.
b.post("/web/stacks/nas/rss/update-rule", [("steps", "patch"), ("steps", "minor"), ("days", "sat"), ("days", "sun"),
                                           ("from", "03:00"), ("until", "05:00"), ("zone", "Europe/Berlin"), ("wait", "3")], htmx=True)
answer("POST", "/api/stacks/local/rss/updates")


# ---- people, tokens, agents, approval

say("people, tokens and an agent token")
people = {name: b.person(name) for name in ("maya", "jonas", "sam")}


def access(name, *lines):
    """the lines of a person's page: (all, group or stack, its name, level)"""
    page = b.get("/settings/people/access?handle=sso:" + name)
    # A first line is for the account at the provider, not only for its name.
    subject = re.search(r'name="subject" value="([^"]*)"', page).group(1)
    form = [("handle", "sso:" + name), ("subject", subject)]
    for kind, called, level in lines:
        value = "all" if kind == "all" else re.search(r'<option value="(%s:[^"]*)"[^>]*>%s\b' % (kind, called), page).group(1)
        form += [("target", value), ("level", level)]
    b.post("/settings/people/access", form)


# Everything of one level is a role: deployer and viewer. sam reaches only some stacks.
access("maya", ("all", "", "deploy"))
access("jonas", ("all", "", "view"))
access("sam", ("group", "media", "propose"), ("group", "apps", "view"), ("stack", "rss", "edit"))
# sam's own browser, for the pictures of a proposal: signed in after the last change of access.
with open(os.path.join(sys.argv[1], "sam.json"), "w") as f:
    json.dump({"origins": [], "cookies": [{"name": c.name, "value": c.value, "domain": "localhost", "path": "/", "expires": -1,
                                          "httpOnly": True, "secure": False, "sameSite": "Lax"} for c in b.person("sam").jar]}, f)
# Git may clone and push the stacks' files.
b.post("/settings/switches/git-access", {"on": "on", "password": b.password})

b.post("/settings/tokens", {"name": "ci-deploys", "role": "deployer", "days": "90", "password": b.password})
b.post("/settings/tokens", {"name": "home-dashboard", "role": "viewer", "days": "365", "password": b.password})
b.post("/settings/agents", [("on", "on"), *[("tool", t) for t in ("guide", "list_stacks", "read_stack", "check_draft", "save_draft")],
                            ("password", b.password)])

# The files stack needs a second person: maya's plan waits for the owner.
say("a deploy that waits for a second person")
b.post("/web/stacks/nas/files/approval/on", {"password": b.password}, htmx=True)
change("local", "files", ("filebrowser/filebrowser:v2.63.22", "filebrowser/filebrowser:v2.63.23"))
# A first sign-in only asks for a role: she signs in again now that she has one.
people["maya"] = b.person("maya").token_of_session()
_, body, _ = people["maya"].post("/web/stacks/nas/files/host/plan", {"action": "up"}, htmx=True)


# ---- what waits

say("leave a plan, a missing secret and an alert destination")
change("local", "media", ("navidrome:0.65.0", "navidrome:0.66.0"), ("memLimit = 256.mib", "memLimit = 384.mib"))
plan("local", "media")
change("local", "git", ('["FORGEJO__security__INSTALL_LOCK"] = "true"',
                        '["FORGEJO__security__INSTALL_LOCK"] = "true"\n      ["FORGEJO__mailer__ENABLED"] = "true"'),
       ('["db-password"] { variable = "FORGEJO__database__PASSWD" }',
        '["db-password"] { variable = "FORGEJO__database__PASSWD" }\n      ["mailer-password"] { variable = "FORGEJO__mailer__PASSWD" }'),
       ('secrets { "db-password" }', 'secrets {\n  "db-password"\n  "mailer-password"\n}'))
b.post("/settings/alerts", [("kind", "ntfy"), ("name", "phone"), ("address", "http://ntfy.example.com/nas-alerts"),
                            ("private", "on"), ("kinds", "deploy_failed"), ("kinds", "app_broke"), ("kinds", "rollback"),
                            ("kinds", "host"), ("kinds", "backup_failed"), ("kinds", "job_failed"),
                            ("kinds", "disk_full")], htmx=True)

# A job leaves its last container behind, which Brine lists as another tool's.
left = subprocess.run(["docker", "ps", "-aq", "--filter", "name=dill-job-"], capture_output=True, text=True, check=True).stdout.split()
if left:
    run("docker", "rm", "-v", *left)
