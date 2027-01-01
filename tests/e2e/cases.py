"""The end-to-end cases. Each makes its own Brine, stacks and images, and
compares data by checksum rather than trusting a status."""

import html
import json
import os
import re
import secrets
import time

from harness import (BUSYBOX, REGISTRY, SNAPSHOT_SCRIPT, Brine, Failure, Paired, Skip, ensure, http_call, in_background,
                     mount, page_text, secret, wait_for)

# Ports after the port base that cases publish besides their Brine's. Podman
# must be told that the first and the last are plain HTTP, so they are fixed.
REGISTRY_PORT, SILENT_PORT, RULE_PORT = 1, 2, 3


def brine_of(case, **kw):
    brine = Brine(case, case.options.image, **kw)
    brine.start()
    return brine


def deployed(case, brine, snapshot=False, suffix="app", host=None, engine=None, **options):
    """a stack with v1 running and known data written over its seed"""
    s = case.stack(brine, suffix, engine, snapshot=snapshot)
    s.build(1)
    s.create(case.options.dill_pkl, host=host, **options)
    first = s.ok()
    s.expect(1)
    s.seeded()
    s.write("state1")
    return s, first


def update_to(s, version, **build):
    """deploy a newer image, which migrates the data, then write known data"""
    s.build(version, **build)
    s.ok()
    s.expect(version)
    s.seeded(version)
    s.write(f"state{version}")


def refused_all(s, label):
    """nothing may start or change while the data is unknown"""
    data, starts = s.checksums(), s.starts()
    for action in ("up", "start", "restart"):
        answer = s.op(action)
        ensure(answer["outcome"] != "success", f"{label}: {action} is refused", answer["raw"])
    ensure(not s.running() and s.starts() == starts, f"{label}: nothing started", s.service())
    ensure(s.checksums() == data, f"{label}: the refused requests changed no data")


def deploy(case):
    s, _ = deployed(case, brine_of(case))
    data, service = s.checksums(), s.service()
    s.ok()
    ensure(s.service() == service and s.checksums() == data, "deploying again keeps the image and the data", s.service())
    s.ok("restart")
    s.expect(1)
    ensure(s.checksums() == data, "the data survives a restart")
    ensure(s.succeeded_in_history(), "History records the deploy", s.history()[:500])


def update(case):
    engine = case.engine
    port = case.options.port_base + REGISTRY_PORT
    registry = case.note("container", case.prefix + "-registry")
    engine.pull(REGISTRY)
    engine.run("run", "-d", "--name", registry, "-p", f"127.0.0.1:{port}:5000", REGISTRY)
    brine = brine_of(case)
    s = case.stack(brine)
    ref = f"localhost:{port}/{s.name}:latest"
    push = ["push", "-q", "--tls-verify=false", ref] if engine.kind == "podman" else ["push", "-q", ref]
    s.build(1, ref)
    wait_for(lambda: engine.succeeds(*push), 60, "the registry")
    s.create(case.options.dill_pkl, image=ref, pull="missing")
    s.ok()
    s.expect(1)
    s.seeded()
    s.write("state1")
    data = s.checksums()

    def pulled():
        def answered():
            status, body = brine.api("POST", f"/api/stacks/{s.at}/update/pull")
            return None if "(host_not_ready" in body else (status, body)  # as op does
        status, body = wait_for(answered, 90, f"the host of {s.name} to be ready to pull")
        ensure(status == 200, "Update pulled", (status, body))
        return json.loads(body)

    ensure(pulled().get("up_to_date") is True, "nothing newer says up to date")
    # v2 goes to the registry only: the host keeps v1 under the tag until Update pulls.
    s.build(2, ref, writes=False)
    engine.run(*push)
    engine.run("rmi", ref)
    engine.run("tag", s.images[1], ref)
    ensure(s.on(1), "v1 still runs before the update", s.service())
    review = pulled()
    ensure(review.get("up_to_date") is False and review.get("request_id"), "the review holds the newer image", review)
    ensure(s.on(1), "pulling changes no container", s.service())
    s.ok("update", {"request": review["request_id"]})
    s.expect(2)
    ensure(s.checksums() == data, "the named volume is unchanged by the update")


def rollback(case):
    s, _ = deployed(case, brine_of(case), health=("test ! -f /tmp/bad", "interval = 1.s retries = 2"))
    data, starts = s.checksums(), s.starts()
    s.build(2, writes=False, extra="touch /tmp/bad; ")
    answer = s.op("up", {"rollback": True})
    ensure(answer["outcome"] != "success", "an unhealthy update is not a success", answer["raw"])
    ensure("rolled_back" in answer["raw"], "it says it was rolled back", answer["raw"])
    ensure(s.starts() > starts, "the new container did start")
    s.expect(1)
    ensure(s.checksums() == data, "rollback leaves the data as it was")


def recover(case):
    brine = brine_of(case)
    # Healthy at once, unless the flag holds the check long enough to kill Brine.
    s, _ = deployed(case, brine, health=("if [ -f /ctl/slow ]; then sleep 60; exit 1; fi",
                                         "interval = 1.s timeout = 30.s retries = 3"))
    data, starts = s.checksums(), s.starts()
    s.build(2, writes=False)
    s.mode("slow", "1")
    thread, box = in_background(lambda: s.op("up", {"rollback": True}))
    wait_for(lambda: s.starts() > starts, 120, "the new container to start")
    brine.kill()
    thread.join(400)
    ensure(not thread.is_alive(), "the interrupted call ended")
    ensure(box.get("result", {}).get("outcome") != "success", "an interrupted update is not a success", box)
    s.mode("slow")
    brine.resume()
    s.acknowledge()
    s.ok("recover", {"choice": "previous"})
    s.expect(1)
    ensure(s.checksums() == data, "recover leaves the data as it was")
    s.ok()


def goback(case):
    s, first = deployed(case, brine_of(case), snapshot=True)
    ensure(first["request"], "the first deploy names its request", first["raw"])
    at_first = s.checksums()
    update_to(s, 2)
    at_second = s.checksums()

    plan = s.plan(goback=first["request"])
    # The offer's box holds the form fields that ticking it sends.
    offer = re.search(r'data-host-restore-offer="app"><input[^>]*data-set=\'([^\']*)\'', plan["html"])
    ensure(offer, "go back offers the matching restore", plan["text"][:600])
    ensure("not data" in plan["text"], "without it, the review says data stays", plan["text"][:600])
    restore = json.loads(html.unescape(offer.group(1)))["restore"]
    ensure(restore, "the offer names what it restores", offer.group(1))
    plan = s.plan(goback=first["request"], restore=restore)
    ensure("Restore app from the snapshot" in plan["text"], "the ticked review says data is restored", plan["text"][:600])
    s.refused(plan, "stack's name", confirm=False)
    ensure(s.on(2) and s.checksums() == at_second, "it needs the stack's name", s.service())
    s.reviewed(goback=first["request"], restore=restore)
    s.expect(1)
    wait_for(lambda: s.checksums() == at_first, 60, "the first data to be back")

    update_to(s, 2)
    data = s.checksums()
    s.ok("goback", {"request": first["request"]})
    s.expect(1)
    ensure(s.checksums() == data, "going back without a restore keeps the data")


def snapshot(case):
    s, _ = deployed(case, brine_of(case), snapshot=True)
    before = s.checksums()
    update_to(s, 2)
    after = s.checksums()
    saved = s.snapshots()
    ensure(len(saved) == 1 and saved[0]["state"] == "saved", "the update saved first", saved)
    first = saved[0]["id"]
    ensure(s.checksums("bak", first) == before, "the saved copy holds the data as it was")

    answer = s.restore(first)
    ensure(answer["outcome"] == "success", "the restore succeeds", answer["raw"])
    s.expect(1)
    ensure(s.checksums() == before, "the restore puts the data back")

    safety = [x for x in s.snapshots() if x.get("kind") == "safety" and x["state"] == "saved"]
    ensure(safety, "a safety copy is listed", s.snapshots())
    s.reviewed(restore=f"app:{safety[0]['id']}")
    s.expect(2)
    wait_for(lambda: s.checksums() == after, 60, "the restore to be undone")


# The commands of the example in the documentation, "Save data before updates".
GUIDE_SAVE = ("cd /backups && f=$DILL_SNAPSHOT_ID.tar && tar -cf $f.tmp -C /data . && "
              "sha256sum < $f.tmp > $f.sha256 && mv $f.tmp $f")
GUIDE_REMOVE = r'cd /backups && f=${DILL_SNAPSHOT_ID:?}.tar && rm -f \"$f\" \"$f.sha256\"'


def guide_snapshot(remove=False):
    """the guide's example, keeping one; its remove fails while /ctl/fail is there"""
    line = f'remove {{ "sh"; "-c"; "test ! -f /ctl/fail && {GUIDE_REMOVE}" }}' if remove else ""
    return f'''snapshot {{
        image = "{BUSYBOX}"
        save {{ "sh"; "-c"; "{GUIDE_SAVE}" }}
        {line}
        keep {{ count = 1 }}
        mounts {{ {mount("data")} {mount("bak", "/backups")} {mount("ctl")} }}
      }}'''


def remove(case):
    """expired snapshots: kept without a remove command, after a failed remove and
    after a rollback, and deleted by the next deploy that succeeds"""
    health = ("test ! -f /tmp/bad", "interval = 1.s retries = 2")
    s, _ = deployed(case, brine_of(case), snapshot=guide_snapshot(), health=health)
    update_to(s, 2)
    update_to(s, 3)

    def states():
        return {x["id"]: x["state"] for x in s.snapshots()}

    def ids(state):
        return [i for i, was in states().items() if was == state]

    def files():
        """checksum of each file by its name"""
        return {name.removeprefix("./"): digest for digest, name in map(str.split, s.checksums("bak").splitlines())}

    ensure(len(ids("expired")) == 1 and len(ids("saved")) == 1, "one is expired and one is kept", states())
    old, new = ids("expired")[0], ids("saved")[0]
    before = files()
    of_new = {f"{new}.tar", f"{new}.tar.sha256"}
    ensure(set(before) == {f"{old}.tar", f"{old}.tar.sha256"} | of_new, "each has an archive and its checksum", before)

    s.ok("up", {"remove_snapshots": True})
    ensure(states() == {old: "expired", new: "saved"} and files() == before,
           "without a remove command nothing is deleted", (states(), files()))

    s.put(snapshot=guide_snapshot(remove=True), health=health)
    s.ok()
    ensure(states()[old] == "expired" and files() == before, "nor by a request that does not ask", (states(), files()))

    s.mode("fail", "1")
    answer = s.ok("up", {"remove_snapshots": True})
    ensure(f"remove app {old}: remove_failed" in answer["raw"], "the answer reports the failed remove", answer["raw"])
    ensure("expired snapshot not deleted" in s.history(), "History reports it", s.history()[:600])
    ensure(states() == {old: "remove_failed", new: "saved"} and files() == before, "it deleted nothing", (states(), files()))
    s.mode("fail")

    answer = s.ok("up", {"remove_snapshots": True})
    ensure(f"remove app {old}: removed" in answer["raw"], "the next deploy tries it again", answer["raw"])
    ensure(states() == {old: "removed", new: "saved"}, "only the expired one is removed", states())
    ensure(files() == {name: before[name] for name in of_new}, "its files are gone and the newer ones are unchanged", files())

    # This one's save would expire the kept one, had the deploy succeeded.
    s.build(4, writes=False, extra="touch /tmp/bad; ")
    answer = s.op("up", {"rollback": True, "remove_snapshots": True})
    ensure("rolled_back" in answer["raw"], "the unhealthy update was rolled back", answer["raw"])
    s.expect(3)
    left = files()
    ensure(states()[new] == "saved" and {name: left.get(name) for name in of_new} == {name: before[name] for name in of_new},
           "a rolled-back deploy deletes nothing", (states(), left))


def broken_restore(s, saved, mark):
    """write known data, then fail a restore half way"""
    s.write(mark)
    good, starts = s.checksums(), s.starts()
    s.mode("restore", "failpartial")
    answer = s.restore(saved)
    s.mode("restore")
    ensure(answer["outcome"] != "success", f"{mark}: a failed restore is not a success", answer["raw"])
    ensure(s.value() == "PARTIAL" and not s.running() and s.starts() == starts,
           f"{mark}: partial data and nothing started", (s.value(), s.service(), answer["raw"]))
    ensure(s.offers() == ["retry", "safety", "accept"], f"{mark}: three ways out are offered", s.offers())
    refused_all(s, mark)
    return good


def restore_safety(s):
    found = re.search(r"data-unknown-safety\b[^>]*?hx-vals='([^']+)'", s.page())
    ensure(found, "the safety copy way names a snapshot")
    s.reviewed(**json.loads(html.unescape(found.group(1))))


def accept_data(s, **extra):
    """run on the partial data; returns its checksums"""
    partial = s.checksums()
    plan = s.plan(accept="app")
    s.refused(plan, "stack's name", confirm=False, **extra)
    ensure(not s.running(), "accepting needs the stack's name", s.service())
    s.reviewed(accept="app", extra=extra)
    wait_for(s.running, 90, "the service to run on the accepted data")
    ensure(s.checksums() == partial, "accepting keeps the data as it is")


def with_snapshot(case):
    brine = brine_of(case)
    s, _ = deployed(case, brine, snapshot=True)
    first = s.checksums()
    update_to(s, 2)
    return brine, s, first, s.snapshots()[0]["id"]


def failed_restore(case):
    _, s, first, saved = with_snapshot(case)

    broken_restore(s, saved, "retry")
    s.reviewed(restore=f"app:{saved}")
    s.expect(1)
    ensure(s.checksums() == first and s.offers() == [], "retry restores the snapshot", s.offers())

    good = broken_restore(s, saved, "safety")
    restore_safety(s)
    wait_for(s.running, 90, "the service after restoring the safety copy")
    ensure(s.checksums() == good and s.offers() == [], "the safety copy puts the data back", s.offers())

    broken_restore(s, saved, "accept")
    accept_data(s)
    ensure(s.offers() == [], "accepting clears unknown", s.offers())
    s.ok()


def killed_restore(case):
    brine, s, first, saved = with_snapshot(case)
    starts = s.starts()
    s.mode("restore", "slowpartial")
    thread, box = in_background(lambda: s.restore(saved))
    wait_for(lambda: s.value() == "PARTIAL", 120, "the restore command to be writing")
    brine.kill()
    thread.join(400)
    ensure(not thread.is_alive(), "the interrupted call ended")
    ensure(box.get("result", {}).get("outcome") != "success", "a killed restore is not a success", box)
    brine.resume()
    ensure(not s.running() and s.starts() == starts, "nothing started after the kill", s.service())
    refused_all(s, "before acknowledging")
    s.acknowledge()
    s.mode("restore")
    ensure(s.offers() == ["retry", "safety", "accept"], "three ways out are offered", s.offers())
    refused_all(s, "after acknowledging")

    # The orphaned command may still be running.
    wait_for(lambda: s.in_volume("ctl", "cat /d/slow-ended 2>/dev/null || true"), 90, "the orphaned restore command to end")
    s.reviewed(restore=f"app:{saved}")
    s.expect(1, 120)
    ensure(s.checksums() == first and s.offers() == [], "retry restores the snapshot", s.offers())


def remade(case):
    """a stack deleted and made again meets the earlier stack's data"""
    brine = brine_of(case)
    s, _ = deployed(case, brine, snapshot=True)
    data = s.checksums()

    def make_again(dill=case.options.dill_pkl, deploy=True):
        s.teardown()
        status, body = brine.api("DELETE", f"/api/stacks/{s.at}")
        ensure(status in (200, 204), "deleted the stack", (status, body))
        ensure(s.checksums() == data, "teardown and delete keep the volume")
        s.build(1)
        s.create(dill)
        if not deploy:
            return
        answer = s.op()
        ensure(answer["outcome"] != "success" and not s.running(), "the first deploy is refused, nothing starts", answer["raw"])
        ensure(s.checksums() == data, "the refusal changes no data")

    make_again()
    plan = s.plan()
    ensure('name="take_over"' in plan["html"], "the review asks to take over the old data", plan["text"][:600])
    s.refused(plan, "take-over")
    ensure(not s.running(), "without taking over nothing starts", s.service())
    s.reviewed(extra={"take_over": "on"})
    s.expect(1)
    ensure(s.checksums() == data, "the new stack runs on the old data unchanged")

    # And where the earlier stack's restore left the data unknown.
    update_to(s, 2)
    broken_restore(s, s.snapshots()[0]["id"], "remade")
    data = s.checksums()
    make_again(deploy=False)
    starts = s.starts()

    def accept(**extra):
        return s.op("accept-data", {"services": ["app"], "confirm": s.name, **extra})

    answer = accept()
    ensure("restore_may_still_be_writing" in answer["raw"], "the first call asks the host and finds the data unknown", answer["raw"])
    answer = accept(may_be_writing=True)
    found = re.search(r"take_over_needs_review: existing volumes ([\w.-]+(?:, [\w.-]+)*)", answer["raw"])
    ensure(found, "it names the volumes to take over", answer["raw"])
    ensure(not s.running() and s.starts() == starts and s.checksums() == data, "the refusals start and change nothing", s.service())
    answer = accept(may_be_writing=True, take_over_volumes=found.group(1).split(", "))
    ensure(answer["outcome"] == "success", "accepted with the volumes named", answer["raw"])
    wait_for(s.running, 90, "the service to run on the accepted data")
    ensure(s.checksums() == data, "accepting keeps the data as it is")
    s.ok()


def job(case):
    brine = brine_of(case)

    def one(name, command, more=""):
        return (f'["{name}"] {{ image = "{BUSYBOX}"; trigger = "manual"; {more} command {{ "sh"; "-c"; "{command}" }} '
                f'mounts {{ {mount("data")} {mount("ctl")} }} }}')
    jobs = "jobs { " + " ".join([
        one("ok", "cp /data/blob /ctl/copy"),
        one("bad", "exit 3"),
        one("slow", "sleep 40; echo ended >> /ctl/slow-ended"),
    ]) + " }"
    s, _ = deployed(case, brine, jobs=jobs)
    data = s.checksums()

    run = run_job(s, "ok")
    ensure(run["state"] == "succeeded", "the job succeeds", run)
    copied = s.in_volume("ctl", "sha256sum < /d/copy")
    ensure(copied == s.in_volume("data", "sha256sum < /d/blob"), "the job ran and read the data", copied)
    run = run_job(s, "bad")
    ensure(run["state"] == "failed", "a non-zero exit is not a success", run)

    started = s.op("job", {"job": "slow"})
    ensure(started["status"] == 200, "the start answers while the job runs", started["raw"])
    again = s.op("job", {"job": "slow"})
    ensure(again["status"] == 409 and "job_running" in again["raw"], "a second start is refused", again["raw"])
    brine.kill()
    brine.resume()
    run = ended_run(s, "slow", started["run"])
    if run["state"] != "succeeded":  # cut off with Brine, so it has to be asked for
        run = run_job(s, "slow", retry_job=True)
    ensure(run["state"] == "succeeded", "the job can end after Brine was away", run)
    ensure(s.checksums() == data, "jobs left the data as it was")

    # A change of jobs alone is a change to deploy, and replaces nothing.
    def planned():
        def answered():  # as op does: a host that is not ready is asked again
            got = brine.api("POST", f"/api/stacks/{s.at}/plan", {})
            return None if "(host_not_ready" in got[1] else got
        status, body = wait_for(answered, 90, "the host to be ready to plan")
        ensure(status == 200, "planned", (status, body))
        body = json.loads(body)
        return body["up_to_date"], [(j["job"], j["change"]) for j in body["plan"].get("jobs", [])]

    app = s.engine.run("inspect", f"{s.name}_app", "--format", "{{.Id}}")
    ensure(planned() == (True, []), "what is deployed is up to date", planned())
    s.put(jobs="jobs { " + one("ok", "echo changed > /ctl/copy") + " " + one("late", "true") + " }")
    ensure(planned() == (False, [("bad", "removed"), ("late", "added"), ("ok", "changed"), ("slow", "removed")]), "the plan names the jobs", planned())
    s.ok()
    ensure(planned() == (True, []), "then it is up to date", planned())
    status, body = brine.api("POST", f"/api/stacks/{s.at}/jobs/ok/run", {})
    ensure(status == 200, "started as last deployed", (status, body))
    wait_for(lambda: s.in_volume("ctl", "cat /d/copy") == "changed", 60, "the changed job to run")
    # So is a schedule alone.
    s.put(jobs="jobs { " + one("ok", "echo changed > /ctl/copy", 'schedule { at = "07:40"; day = "sunday"; zone = "Europe/Berlin" }') + " " + one("late", "true") + " }")
    ensure(planned() == (False, [("ok", "changed")]), "the plan names the job with the schedule", planned())
    s.ok()
    ensure(planned() == (True, []), "then it is up to date", planned())
    ensure(s.engine.run("inspect", f"{s.name}_app", "--format", "{{.Id}}") == app, "app's container is the same")


def scheduled(case):
    """a job due in two minutes starts by itself, once, also after Brine was killed"""
    brine = brine_of(case)
    s, _ = deployed(case, brine)

    def ticks():
        return int(s.in_volume("ctl", "cat /d/ticks 2>/dev/null | wc -l"))

    def listed():
        status, body = brine.api("GET", f"/api/stacks/{s.at}/jobs")
        return next((j for j in json.loads(body)["jobs"] if j["name"] == "tick"), None) if status == 200 else None

    # Set just before the deploy that brings the job: only later times run.
    at = time.strftime("%H:%M", time.gmtime(time.time() + 150))
    s.put(jobs=f'jobs {{ ["tick"] {{ image = "{BUSYBOX}"; trigger = "manual"; schedule {{ every = 15.min; at = "{at}"; zone = "UTC" }} '
               f'command {{ "sh"; "-c"; "echo ran >> /ctl/ticks" }} mounts {{ {mount("ctl")} }} }} }}')
    s.ok()
    due = wait_for(lambda: (listed() or {}).get("next"), 60, "the job to have its next time")
    ensure(due[11:16] == at and ticks() == 0, "it is due at its time and has not run", (due, at))

    wait_for(lambda: ticks() == 1, 240, "the job to start by itself")
    run = wait_for(lambda: next(iter(runs_of(s, "tick")), None), 30, "the run to be listed")
    ensure(run.get("cause") == "schedule" and run.get("actor") == "schedule", "the schedule started it", run)
    ensure(ended_run(s, "tick", run["id"])["state"] == "succeeded", "the run succeeds", runs_of(s, "tick"))

    # The time is still the newest due one, within its late limit.
    brine.kill()
    brine.resume()
    after = wait_for(lambda: (listed() or {}).get("next"), 90, "Brine to know the schedule again")
    ensure(after > due, "the next time is a later one", (due, after))
    time.sleep(30)
    ensure(ticks() == 1 and len(runs_of(s, "tick")) == 1, "it did not start a second time", runs_of(s, "tick"))


def saves_scheduled(case):
    """two services due at one time are saved by one request, once, also after Brine was killed; one is paused and resumed"""
    case.engine.pull(BUSYBOX)
    brine = brine_of(case)
    s = case.stack(brine)
    for volume in ("db", "dbbak"):  # the harness removes the others
        case.note("volume", f"{s.name}_{volume}")
    s.build(1)
    status, body = brine.api("POST", "/api/stacks", {"name": s.name, "pkl_content": save_recipe(s)})
    ensure(status == 201, "created the stack", (status, body))
    s.schema(case.options.dill_pkl)
    s.ok()
    s.expect(1)
    s.seeded()
    wait_for(lambda: s.in_volume("db", "cat /d/value 2>/dev/null || true") == "seed", 60, "db's seed")

    def listed():
        status, body = brine.api("GET", f"/api/stacks/{s.at}/jobs")
        return {x["service"]: x for x in json.loads(body).get("saves", [])} if status == 200 else {}

    def both(has):
        saves = listed()
        return sorted(saves) == ["app", "db"] and all(has(x) for x in saves.values()) and saves

    def snapshots():
        return sorted(x["service"] for x in s.snapshots() if x.get("kind") == "scheduled" and x["state"] == "saved")

    def change(verb):
        status, body = brine.api("POST", f"/api/stacks/{s.at}/saves/db/{verb}")
        ensure(status == 204, f"{verb} db's save", (status, body))

    # Set just before the deploy that brings the schedules: only later times run.
    at = time.strftime("%H:%M", time.gmtime(time.time() + 150))
    schedule = f'\n      schedule {{ every = 15.min; at = "{at}"; zone = "UTC" }}'
    status, body = brine.api("PUT", f"/api/stacks/{s.at}", {"pkl_content": save_recipe(s, app_extra=schedule, db_extra=schedule)})
    ensure(status == 200, "saved the schedules", (status, body))
    s.ok()
    first = wait_for(lambda: both(lambda x: "next" in x), 60, "both saves to have their next time")
    due = first["app"]["next"]
    ensure(due == first["db"]["next"] and due[11:16] == at and not snapshots(), "both are due at one time and nothing is saved", (first, at))

    change("pause")
    paused = listed()
    ensure("next" not in paused["db"] and paused["db"].get("paused") and paused["app"].get("next") == due, "db's save alone is paused", paused)
    change("resume")
    resumed = listed()["db"]
    ensure(resumed.get("next") == due and "paused" not in resumed, "resumed before its time", resumed)

    done = wait_for(lambda: both(lambda x: x.get("last", {}).get("outcome") == "succeeded"), 300, "both to be saved by their schedule")
    ensure(done["app"]["last"]["request"] == done["db"]["last"]["request"] and done["app"]["last"]["actor"] == "schedule",
           "one request of the schedule saved both", done)
    ensure(snapshots() == ["app", "db"], "each has one snapshot", s.snapshots())

    # The time is still the newest due one, within its late limit.
    brine.kill()
    brine.resume()
    after = wait_for(lambda: both(lambda x: "next" in x), 90, "Brine to know the schedules again")
    ensure(after["app"]["next"] > due, "the next time is a later one", (due, after))
    time.sleep(30)
    ensure(listed()["app"]["last"] == done["app"]["last"] and snapshots() == ["app", "db"], "nothing was saved a second time", (listed(), s.snapshots()))


def meets(case):
    """a deploy that a running job is in the way of: refused, then agreed to, and the job starts again"""
    brine = brine_of(case)
    s, _ = deployed(case, brine, jobs=slow_job(600, again=5))
    data = s.checksums()

    def runs():
        return runs_of(s)

    s.build(2, writes=False)
    run = s.op("job", {"job": "slow"})
    ensure(run["status"] == 200, "the job starts", run["raw"])
    held = s.op()
    ensure(held["status"] == 409 and "job_running" in held["raw"], "the deploy is refused over the job", held["raw"])
    named = held.get("runs", [])
    ensure([(r["id"], r["job"], r["can_stop"]) for r in named] == [(run["run"], "slow", True)], "it names the run", named)
    ensure(s.on(1) and [r["state"] for r in runs()] == ["running"], "nothing was changed and the job runs on", (s.service(), runs()))

    s.ok("up", {"stop_runs": [run["run"]]})
    s.expect(2)
    again = wait_for(lambda: next((r for r in runs() if r.get("cause") == "after_deploy"), None), 180, "the job to start again")
    stopped = next(r for r in runs() if r["id"] == run["run"])
    ensure(stopped["state"] == "stopped" and stopped.get("stopped_by_deploy"), "the first run is stopped, not failed", stopped)
    ensure(ended_run(s, "slow", again["id"])["state"] == "succeeded", "the new run succeeds", runs())
    ensure(len(runs()) == 2, "it was started again once", runs())
    ensure(reached_end(s) == 1, "only the new run reached its end", (reached_end(s), runs()))
    ensure(s.checksums() == data, "the data is as it was")


def slow_job(seconds, again=None):
    """a job that has the app's data, so a deploy that replaces app would take it away

    again: how long each run after the first takes. A run that is stopped may
    still end by itself before the engine kills it, so one that must not reach
    its end has to be far from it on the slowest machine."""
    if again is not None:
        seconds = f"$(if mkdir /ctl/ran 2>/dev/null; then echo {seconds}; else echo {again}; fi)"
    return job_that(f"sleep {seconds}")


# A job that runs until let_end, however slow the machine is.
HELD_JOB = "until [ -e /ctl/let-end ]; do sleep 1; done"


def let_end(s):
    s.in_volume("ctl", "touch /d/let-end", write=True)


def job_that(does):
    return (f'jobs {{ ["slow"] {{ image = "{BUSYBOX}"; trigger = "manual"; '
            f'command {{ "sh"; "-c"; "{does}; echo ended >> /ctl/slow-ended" }} '
            f'mounts {{ {mount("data")} {mount("ctl")} }} }} }}')


def runs_of(s, job="slow"):
    status, body = s.brine.api("GET", f"/api/stacks/{s.at}/jobs/{job}/runs")
    return json.loads(body) if status == 200 else []


def started_job(s, job="slow"):
    run = s.op("job", {"job": job})
    ensure(run["status"] == 200, "the job starts", run["raw"])
    return run["run"]


def reached_end(s):
    """how many runs of the slow job ran to their end"""
    return int(s.in_volume("ctl", "cat /d/slow-ended 2>/dev/null | wc -l"))


def waits(case):
    """a reviewed deploy and a Git auto-deploy wait for a job, across a restart of Brine, and then go out once"""
    brine = brine_of(case)
    s, _ = deployed(case, brine, jobs=job_that(HELD_JOB))
    g = case.stack(brine, "git")
    for version in (1, 2):
        g.build(version, f"localhost/{g.name}:c{version}", writes=False)
    repo = f"/data/e2e-repos/{g.name}"

    def commit(version):
        local = os.path.join(case.options.work, case.short + "-compose.pkl")
        with open(local, "w") as f:
            f.write(g.recipe(image=f"localhost/{g.name}:c{version}", jobs=job_that(HELD_JOB)))
        case.engine.run("cp", local, f"{brine.name}:{repo}/compose.pkl")
        brine.exec("sh", "-c", f"cd {repo} && chown root:root compose.pkl dill.pkl && git add -A && "
                   "git -c user.name=e2e -c user.email=e2e@invalid commit -qm change")

    brine.exec("sh", "-c", f"mkdir -p {repo} && git init -q -b main {repo}")
    case.engine.run("cp", case.options.dill_pkl, f"{brine.name}:{repo}/dill.pkl")
    commit(1)
    status, body = brine.api("POST", "/api/stacks/git", {"name": g.name, "git": {"url": repo, "branch": "main"}})
    ensure(status == 201, "made the Git stack", (status, body))
    g.ok()
    g.expect(1)

    def waiting(stack):
        status, body = brine.api("GET", f"/api/stacks/{stack.at}/waiting")
        return json.loads(body) if status == 200 else {}

    s.build(2, writes=False)
    s_run, g_run = started_job(s), started_job(g)
    commit(2)
    status, body = brine.api("PATCH", f"/api/stacks/{g.at}/git", {"auto_deploy": True, "poll_interval": "1m", "read_only": True})
    ensure(status in (200, 204), "turned auto-deploy on", (status, body))
    plan = s.plan()
    _, _, headers = brine.post(f"/web/stacks/{s.at}/host/apply", {"request": plan["request"], "confirm": s.name, "wait": "on"})
    ensure(headers.get("X-Brine-Host-Apply") == "waiting", "the reviewed deploy waits", plan["text"][:600])
    wait_for(lambda: waiting(g).get("deploy"), 80, "the auto-deploy to wait")
    brine.kill()
    brine.resume()
    held = waiting(s).get("review") or {}
    ensure([r["id"] for r in held.get("runs", [])] == [s_run], "it still waits for the run after a restart", held)
    ensure(waiting(g).get("deploy"), "so does the auto-deploy", waiting(g))
    # Another plan leaves what waits, also once it is discarded, until it waits in its place.
    look = s.plan()
    brine.post(f"/web/stacks/{s.at}/host/discard", {"request": look["request"]})
    ensure((waiting(s).get("review") or {}).get("request") == plan["request"], "a plan that is discarded leaves the one that waits", waiting(s))
    plan = s.plan()
    ensure((waiting(s).get("review") or {}).get("request") != plan["request"], "a new plan does not wait by itself", waiting(s))
    _, _, headers = brine.post(f"/web/stacks/{s.at}/host/apply", {"request": plan["request"], "confirm": s.name, "wait": "on"})
    ensure(headers.get("X-Brine-Host-Apply") == "waiting" and waiting(s)["review"]["request"] == plan["request"],
           "the new one waits in its place", waiting(s))
    ensure(s.on(1) and g.on(1), "nothing was changed meanwhile", (s.service(), g.service()))
    for stack in (s, g):
        let_end(stack)
    for stack, run in ((s, s_run), (g, g_run)):
        ended = ended_run(stack, "slow", run)
        ensure(ended["state"] == "succeeded" and reached_end(stack) == 1, "the job was not cut off", ended)
        stack.expect(2, 120)
        wait_for(lambda: not {"review", "deploy"} & set(waiting(stack)), 60, "nothing to wait any more")
        ensure(len(runs_of(stack)) == 1, "the job was not started again", runs_of(stack))


def job_away(case):
    """a job on a paired host while its agent, then its engine, is away: a run ends as it ended, never as a guess"""
    brine = Brine(case, case.options.image, agents=True)
    host = Paired(case, brine)  # skips where there is no second engine
    brine.start()
    host.start()
    host.pair(case.options.image)
    s, _ = deployed(case, brine, host=host.host, engine=host.engine, jobs=slow_job(25))
    data = s.checksums()

    def agent_back():
        host.runner.run("start", host.agent)
        wait_for(host.connected, 120, "the agent to reconnect", every=2)

    # Back while it runs, and back once it has ended.
    for number, away in enumerate((False, True), 1):
        run = started_job(s)
        host.runner.run("kill", host.agent)
        if away:
            wait_for(lambda: reached_end(s) == number, 90, "the job to end without the agent")
        agent_back()
        ended = ended_run(s, "slow", run)
        ensure(ended["state"] == "succeeded", "the run is read as it ended", ended)
        ensure(reached_end(s) == number and len(runs_of(s)) == number, "it ran once", runs_of(s))
    if case.engine.kind == "docker":  # Podman has no engine that could go away
        run = started_job(s)
        host.outer.run("restart", "-t", "20", host.dind)
        wait_for(lambda: host.engine.run("info", "--format", "{{.ID}}", check=False), 90, "the second engine")
        host.runner.run("restart", host.agent)  # it is in the network of the engine's container
        wait_for(host.connected, 120, "the agent to reconnect", every=2)
        ended = ended_run(s, "slow", run)
        ensure(ended["state"] in ("failed", "unknown") and reached_end(s) == 2, "a run cut off with its engine is no success", ended)
        s.ok("start")
        ensure(run_job(s, "slow", retry_job=True)["state"] == "succeeded", "the job can run again", runs_of(s))
    ensure(s.checksums() == data, "the data is as it was")


def run_job(s, job, **extra):
    """start a job and give its run once it has ended, or what refused the start"""
    answer = s.op("job", {"job": job, **extra})
    if answer["status"] != 200:
        return {"state": "refused", "raw": answer["raw"]}
    return ended_run(s, job, answer["run"])


def ended_run(s, job, run):
    def ended():
        status, body = s.brine.api("GET", f"/api/stacks/{s.at}/jobs/{job}/runs")
        if status != 200:  # such as while the host's agent reconnects
            return None
        return next((r for r in json.loads(body) if r["id"] == run and r["state"] not in ("waiting", "running")), None)
    return wait_for(ended, 180, f"the run of job {job} to end")


def git(case):
    brine = brine_of(case)
    s = case.stack(brine)
    repo = f"/data/e2e-repos/{s.name}"
    for version in (1, 2):
        s.build(version, f"localhost/{s.name}:c{version}")
    silent = f"localhost:{case.options.port_base + SILENT_PORT}/{s.name}:none"

    def commit(image, pull="never"):
        local = os.path.join(case.options.work, case.short + "-compose.pkl")
        with open(local, "w") as f:
            f.write(s.recipe(image=image, pull=pull))
        case.engine.run("cp", local, f"{brine.name}:{repo}/compose.pkl")
        brine.exec("sh", "-c", f"cd {repo} && chown root:root compose.pkl dill.pkl && git add -A && "
                   "git -c user.name=e2e -c user.email=e2e@invalid commit -qm change")
        return brine.exec("git", "-C", repo, "rev-parse", "HEAD")

    brine.exec("sh", "-c", f"mkdir -p {repo} && git init -q -b main {repo}")
    case.engine.run("cp", case.options.dill_pkl, f"{brine.name}:{repo}/dill.pkl")
    commit(f"localhost/{s.name}:c1")
    status, body = brine.api("POST", "/api/stacks/git", {"name": s.name, "git": {"url": repo, "branch": "main"}})
    ensure(status == 201, "made the Git stack", (status, body))
    s.ok()
    s.expect(1)
    s.seeded()
    s.write("state1")
    # Committed before auto-deploy is on, so that its first pass finds it.
    second = commit(f"localhost/{s.name}:c2")
    status, body = brine.api("PATCH", f"/api/stacks/{s.at}/git",
                             {"auto_deploy": True, "poll_interval": "1m", "read_only": True})
    ensure(status in (200, 204), "turned auto-deploy on", (status, body))

    def sends(revision):
        # The folder is the stack's ID, which nothing outside Brine knows; the revision says whose a record is.
        out = brine.exec("sh", "-c", "cat /data/host-deploys/*/*.json")
        decoder, found, at = json.JSONDecoder(), [], 0
        while at < len(out):
            if out[at].isspace():
                at += 1
                continue
            record, at = decoder.raw_decode(out, at)
            if record.get("sent_at") and record.get("revision") and revision.startswith(record["revision"]):
                found.append(record)
        return found

    s.expect(2, 200)
    s.seeded(2)
    ensure(len(sends(second)) == 1, "the commit was sent once", sends(second))

    # A registry that accepts and never answers: the pull times out, a passing
    # reason, so the commit is sent three times in all and then no more. Podman
    # must not be told it is plain HTTP: there it waits for a TLS handshake for
    # seconds, but for a plain answer until Dill's five minutes are up.
    s.write("state2")
    data = s.checksums()
    registry = case.note("container", case.prefix + "-silent")
    case.engine.run("run", "-d", "--name", registry, "-p", f"127.0.0.1:{case.options.port_base + SILENT_PORT}:5000",
                    BUSYBOX, "nc", "-lk", "-p", "5000", "-e", "sleep", "3600")
    third = commit(silent, pull="missing")

    def restart():  # a pass runs as Brine starts, without waiting for the interval
        brine.kill()
        brine.resume()

    def three_answered():
        got = sends(third)
        return len(got) >= 3 and all(r.get("outcome") for r in got)

    restart()
    try:
        wait_for(three_answered, 480, "three sends of the commit and their answers", every=5)
    except Failure as e:
        # What the host said decides whether a commit is sent again.
        told = [(r.get("outcome"), r.get("reason"), r.get("result")) for r in sends(third)]
        raise Failure(f"{e} :: the sends: {json.dumps(told)[:3000]}")
    # The next pass says on the stack's page what it came to, so once it has,
    # it has either sent the commit a fourth time or left it alone.
    restart()

    def passed():
        page = s.page()
        return 'id="git-auto-deploy-last"' in page and "None since Brine started" not in page
    wait_for(passed, 120, "the pass after the third send")
    got = sends(third)
    ensure(len(got) == 3 and all(r.get("outcome") == "declined" for r in got),
           "declined three times and then left alone", [(r.get("outcome"), r.get("reason")) for r in got])
    ensure(s.on(2) and s.checksums() == data, "the old container and data stay through it", s.service())


def paired(case):
    brine = BackupBrine(case, case.options.image, agents=True)
    host = Paired(case, brine)  # skips where there is no second engine
    brine.start()
    host.start()
    host.pair(case.options.image)
    s = case.stack(brine, engine=host.engine, snapshot=True)
    s.build(1)
    s.create(case.options.dill_pkl, host=host.host)
    s.ok()
    s.expect(1)
    s.seeded()
    s.write("state1")
    before = s.checksums()
    ensure(not case.engine.lines("ps", "-aq", "--filter", f"label=dill.stack={s.name}"),
           "it runs on the paired host, not on Brine's own machine")
    update_to(s, 2)
    after = s.checksums()
    answer = s.restore(s.snapshots()[0]["id"])
    ensure(answer["outcome"] == "success", "the restore succeeds on the paired host", answer["raw"])
    s.expect(1)
    ensure(s.checksums() == before, "the restore puts the paired host's data back")

    host.runner.run("kill", host.agent)
    wait_for(lambda: not host.connected(), 120, "the host to show as disconnected", every=2)
    answer = s.op()
    ensure(answer["outcome"] != "success", "a disconnected host is not a success", answer["raw"])
    host.runner.run("start", host.agent)
    wait_for(host.connected, 120, "the agent to reconnect", every=2)
    safety = [x for x in s.snapshots() if x.get("kind") == "safety" and x["state"] == "saved"]
    s.reviewed(restore=f"app:{safety[0]['id']}")
    s.expect(2)
    wait_for(lambda: s.checksums() == after, 60, "the restore to be undone on the paired host")

    # A scheduled save, on the paired host too.
    scheduled_recipe = s.recipe().replace(
        "restore = save", f'restore = save\n        schedule {{ at = "{half_a_day_away()}"; zone = "UTC" }}')
    status, body = brine.api("PUT", f"/api/stacks/{s.at}", {"pkl_content": scheduled_recipe})
    ensure(status == 200, "saved the schedule", (status, body))
    s.reviewed()
    starts = s.starts()
    got = save_now(brine, s)
    ensure(got["outcome"] == "success", "the paired host saves the data", got)
    made = [x["id"] for x in s.snapshots() if x.get("kind") == "scheduled" and x["state"] == "saved"]
    ensure(len(made) == 1 and s.checksums("bak", made[0]) == after, "the scheduled snapshot holds the data", s.snapshots())
    wait_for(lambda: s.starts() == starts + 1, 60, "the service to have been started again")
    s.expect(2)


DILL = "package://pkg.ushd.ca/dill@0.45.0#/dill.pkl"


class Inbox:
    """a destination for alerts, in Brine's own network so that its address is loopback"""

    def __init__(self, case, brine):
        self.engine, self.name = case.engine, case.note("container", case.prefix + "-inbox")
        script = ("mkdir -p /www/cgi-bin; printf '%s\\n' '#!/bin/sh' 'cat >> /told; echo >> /told' "
                  "\"printf 'Content-Type: text/plain\\\\r\\\\n\\\\r\\\\nok'\" > /www/cgi-bin/told; "
                  "chmod +x /www/cgi-bin/told; touch /told; exec httpd -f -p 127.0.0.1:8099 -h /www")
        self.engine.run("run", "-d", "--name", self.name, "--network", "container:" + brine.name, BUSYBOX, "sh", "-c", script)

    def told(self):
        """each alert as its message's words"""
        lines = self.engine.run("exec", self.name, "cat", "/told").splitlines()
        return [json.loads(line)["message"] for line in lines if line.strip()]

    def of(self, *words):
        return [text for text in self.told() if all(word in text for word in words)]


def alerts(case):
    """a failed job is alerted of once, here and on a paired host, and a stopped run never; a failed check takes an update back"""
    brine = Brine(case, case.options.image, agents=True)  # without webhooks: alerts do not need them
    host = Paired(case, brine)
    brine.start()
    host.start()
    host.pair(case.options.image)
    inbox = Inbox(case, brine)
    status, body, _ = brine.post("/settings/alerts", {"name": "inbox", "kind": "webhook", "private": "on",
                                                      "address": "http://127.0.0.1:8099/cgi-bin/told",
                                                      "kinds": ["job_failed", "deploy_failed"]})
    ensure(status == 200, "added the destination", (status, page_text(body)[:300]))
    status, body = brine.api("GET", "/api/alerts")
    saved = json.loads(body)["destinations"]
    ensure(len(saved) == 1, "the destination is saved", body[:300])
    status, body, _ = brine.post(f"/settings/alerts/{saved[0]['id']}/test", {})
    ensure(status == 200 and "Sent." in page_text(body), "the test alert is sent", (status, page_text(body)[:300]))

    def with_jobs(check):
        return ("jobs { " + f'["bad"] {{ image = "{BUSYBOX}"; trigger = "manual"; command {{ "sh"; "-c"; "echo hidden-words; exit 3" }} }} '
                f'["works"] {{ image = "{BUSYBOX}"; command {{ "sh"; "-c"; "{check}" }} }} '
                f'["slow"] {{ image = "{BUSYBOX}"; trigger = "manual"; command {{ "sleep"; "100000" }} }} }}')
    checked = 'hooks { check { "works" } }'
    here, _ = deployed(case, brine, suffix="here", snapshot=checked, jobs=with_jobs("true"))
    there, _ = deployed(case, brine, suffix="there", snapshot=checked, jobs=with_jobs("true"), host=host.host, engine=host.engine)

    def found():
        """the jobs that Needs attention lists, and all it says"""
        status, body = brine.api("GET", "/api/attention")
        ensure(status == 200, "read what needs attention", (status, body))
        return sorted(f["about"]["name"] for f in json.loads(body)["findings"] if f["about"].get("job") == "bad"), body

    for s in here, there:
        run = run_job(s, "bad")
        ensure(run["state"] == "failed" and run.get("exit_code") == 3, "the job fails, and says how", run)
    # Its container is killed, which reads as a failure of the container alone.
    for s in here, there:
        started = s.op("job", {"job": "slow"})
        ensure(started["status"] == 200, "the job starts", started["raw"])
        status, body = brine.api("POST", f"/api/stacks/{s.at}/jobs/slow/runs/{started['run']}/stop", {})
        ensure(status == 200, "asked to stop it", (status, body))
        run = ended_run(s, "slow", started["run"])
        ensure(run["state"] == "stopped", "it is stopped, not failed", run)
    for s in here, there:
        wait_for(lambda: inbox.of("bad", s.name), 240, f"the alert of {s.name}")
    listed, said = found()
    ensure(listed == sorted([here.name, there.name]), "Needs attention lists both once", said)
    ensure("hidden-words" not in "".join(inbox.told()), "what the job printed is in no alert")
    before = len(inbox.of("bad"))
    brine.kill()
    brine.resume()
    inbox.engine.run("restart", inbox.name)  # it has Brine's network, which was remade
    wait_for(host.connected, 120, "the agent to reconnect")

    # The page: the check fails, so the update is taken back.
    for s in here, there:
        data = s.checksums()
        s.build(2, writes=False)
        s.put(snapshot=checked, jobs=with_jobs("exit 4"))
        answer = s.review(rollback="on")
        ensure(answer["outcome"] != "success", "an update whose check fails is not a success", answer)
        s.expect(1)
        ensure(s.checksums() == data, "the data is as it was")
        words = page_text(s.page()) + s.history()
        ensure("works failed" in words, "the page names the check", words[:1500])
        s.put(snapshot=checked, jobs=with_jobs("true"))
        s.reviewed(rollback="on")
        s.expect(2)
    time.sleep(130)  # two more judgements
    ensure(len(inbox.of("bad")) == before, "one alert for each run, also after a restart", inbox.told())
    ensure(not inbox.of("job slow"), "a stopped run sends nothing", inbox.told())
    said = found()[1]
    ensure(not [f for f in json.loads(said)["findings"] if f["about"].get("job") == "slow"], "and is not listed", said)
    inbox.engine.run("rm", "-f", "-v", inbox.name)  # Podman removes it before the container whose network it has


def shared(case):
    """stacks of one repository that import a file outside their folders, here and on a paired host"""
    brine = Brine(case, case.options.image, agents=True)
    host = Paired(case, brine)  # skips where there is no second engine
    brine.start()
    host.start()
    host.pair(case.options.image)
    case.engine.pull(BUSYBOX)
    here, there = case.stack(brine, "here"), case.stack(brine, "there", engine=host.engine)
    alone = case.stack(brine, "alone")
    repo = f"/data/e2e-repos/{case.short}"

    def commit(files):
        for name, text in files.items():
            local = os.path.join(case.options.work, case.short + "-file")
            with open(local, "w") as f:
                f.write(text)
            brine.exec("mkdir", "-p", os.path.dirname(f"{repo}/{name}"))
            case.engine.run("cp", local, f"{brine.name}:{repo}/{name}")
        brine.exec("sh", "-c", f"chown -R root:root {repo} && cd {repo} && git add -A && "
                   "git -c user.name=e2e -c user.email=e2e@invalid commit -qm change")

    def module(zone):
        return (f'import "{DILL}"\n\nfunction app(name: String): dill.Service = new {{\n  image = name\n  pullPolicy = "never"\n  stopGracePeriod = 1.s\n'
                f'  command {{ "sleep"; "100000" }}\n  environment {{ ["TZ"] = "{zone}" }}\n}}\n')

    def recipe_of(s, service, imports=""):
        return (f'amends "{DILL}"\n{imports}\nname = "{s.name}"\nengine = "{s.engine.kind}"\n'
                f'services {{ ["app"] {service} }}\n')

    def zones():
        return [s.engine.run("exec", f"{s.name}_app", "printenv", "TZ") for s in (here, there)]

    def started(s):
        return s.engine.run("inspect", f"{s.name}_app", "--format", "{{.Id}}")

    brine.exec("git", "init", "-q", "-b", "main", repo)
    app = f'= (web.app("{BUSYBOX}")) {{ environment {{ ["OWN"] = "yes" }} }}'
    commit({"shared/web.pkl": module("America/Toronto"), "shared/token.txt": "not theirs",
            "here/compose.pkl": recipe_of(here, app, 'import "../shared/web.pkl"'),
            "there/compose.pkl": recipe_of(there, app, 'import "../shared/web.pkl"'),
            "alone/compose.pkl": recipe_of(alone, f'{{ image = "{BUSYBOX}"; pullPolicy = "never"; stopGracePeriod = 1.s; command {{ "sleep"; "100000" }} }}')})
    status, body = brine.api("POST", "/api/repositories", {"url": repo, "branch": "main"})
    ensure(status in (200, 201), "connected the repository", (status, body))
    path = f"/api/repositories/{json.loads(body)['id']}"
    ensure(sorted(f["path"] for f in json.loads(body)["folders"]) == ["alone", "here", "there"], "found the three stacks", body)
    status, body = brine.api("POST", path + "/stacks", {"stacks": [
        {"folder": "here", "name": here.name}, {"folder": "there", "name": there.name, "host": host.host},
        {"folder": "alone", "name": alone.name}]})
    ensure(status in (200, 201) and '"error"' not in body, "added the stacks", (status, body))
    there.host = host.host

    for s in (here, there, alone):
        s.ok()
        plan = s.plan()
        ensure("data-host-nothing" in plan["html"], "a second plan changes nothing", plan["text"][:600])
        ensure(("1 file" in plan["text"] and "../shared/web.pkl" in plan["text"]) == (s is not alone), "the plan names what the recipe imports", plan["text"][:600])
    ensure(zones() == ["America/Toronto"] * 2, "both use the shared file", zones())
    before = started(alone)

    commit({"shared/web.pkl": module("America/Halifax")})
    status, body = brine.api("POST", path + "/sync")
    ensure(status == 200 and sorted(m.split("/")[1] for m in json.loads(body)["moved"]) == sorted([here.name, there.name]), "the two that import it change", (status, body))
    for s in (here, there):
        plan = s.plan()
        ensure("data-host-nothing" not in plan["html"] and "env.TZ" in plan["text"], "the plan has the change", plan["text"][:900])
        s.ok()
        ensure("data-host-nothing" in s.plan()["html"], "and then nothing is left to change")
    ensure("data-host-nothing" in alone.plan()["html"] and started(alone) == before, "the other stack is as it was")
    ensure(zones() == ["America/Halifax"] * 2, "both use the new file", zones())

    commit({"there/compose.pkl": recipe_of(there, f'{{ image = read("../shared/token.txt").text }}')})
    ensure(brine.api("POST", path + "/sync")[0] == 200, "fetched")
    answer = there.op()
    ensure(answer["outcome"] != "success" and "not theirs" not in answer["raw"], "a file that is not Pkl stays out of reach", answer["raw"])
    ensure(zones() == ["America/Halifax"] * 2, "and nothing was deployed", zones())


class SecretsBrine(Brine):
    """Brine with a volume of secret files at the path the engine has it at, so
    that both mount the same files"""

    def __init__(self, case, image, **kwargs):
        super().__init__(case, image, **kwargs)
        self.volume = case.note("volume", case.prefix + "-secrets")
        self.engine.run("volume", "create", self.volume)
        self.secrets_dir = self.engine.run("volume", "inspect", self.volume, "--format", "{{.Mountpoint}}")

    def run_args(self):
        args = super().run_args()
        at = args.index(self.image)
        return args[:at] + ["-v", f"{self.volume}:{self.secrets_dir}"] + args[at:] + ["--secrets-dir", self.secrets_dir]

    def write_secret(self, stack, name, value):
        # Over standard input: the value is on no command line.
        self.engine.pull(BUSYBOX)
        self.engine.run("run", "--rm", "-i", "-v", f"{self.volume}:/s", BUSYBOX, "sh", "-c",
                        f"umask 077 && mkdir -p /s/{stack} && chmod 755 /s /s/{stack} && cat > /s/{stack}/{name} "
                        f"&& chmod 400 /s/{stack}/{name}", stdin=value)


# Ask the server with the password on standard input. Postgres trusts loopback,
# so it is asked at the container's own address.
PSQL = ('IFS= read -r p; PGPASSWORD="$p" exec psql -w -h "$(hostname -i | cut -d" " -f1)" -U postgres '
        '-v ON_ERROR_STOP=1 -tAc "$1"')
REDIS = 'IFS= read -r p; REDISCLI_AUTH="$p" exec redis-cli "$@"'


def recipes(case):
    """each ready-made stack, created through its page's route and deployed"""
    engine = case.engine
    rootless = (engine.run("info", "--format", "{{.Host.Security.Rootless}}") == "true" if engine.kind == "podman"
                else "rootless" in engine.run("info", "--format", "{{json .SecurityOptions}}"))
    if rootless:
        raise Skip("secret files need a rootful engine")
    brine = SecretsBrine(case, case.options.image)
    brine.start()

    def made(recipe_id, service, port, secret_value=None, **form):
        s = case.stack(brine, recipe_id)
        if "dataVolume" in form:
            case.note("volume", f"{s.name}_{form['dataVolume']}")
        if secret_value is not None:
            brine.write_secret(s.name, form["password"], secret_value)
        status, body, headers = brine.post(f"/web/recipe-stacks/{recipe_id}", {"stack": s.name, "port": port, **form})
        ensure(status == 200 and headers.get("HX-Redirect"), f"created the {recipe_id} stack", (status, page_text(body)[:500]))
        s.ok()
        container = f"{s.name}_{service}"
        return s, container

    def healthy(container):
        wait_for(lambda: engine.run("inspect", container, "--format", "{{.State.Health.Status}}", check=False) == "healthy",
                 180, f"{container} to be healthy")

    def ask(container, script, password, *args):
        p = engine.call("exec", "-i", container, "sh", "-c", script, "sh", *args, stdin=password + "\n")
        return p.returncode, p.stdout.strip()

    def unseen(container, mark):
        processes = engine.run("exec", container, "sh", "-c",
                               "for f in /proc/[0-9]*/cmdline; do tr '\\0' ' ' < $f; echo; done 2>/dev/null; true")
        ensure(processes, f"listed the processes of {container}")
        logs = engine.call("logs", container)
        for where, text in (("configuration", engine.run("inspect", container)), ("process list", processes),
                            ("process list the engine shows", engine.run("top", container)),
                            ("logs", logs.stdout + logs.stderr)):
            ensure(mark not in text, f"the password of {container} is not in its {where}")

    def recreated(s, container):
        """remove the container and deploy again, which makes another"""
        old = engine.run("inspect", container, "--format", "{{.Id}}")
        engine.run("stop", container)
        code = engine.run("inspect", container, "--format", "{{.State.ExitCode}}")
        ensure(code == "0", f"{container} stops itself when told to", code)
        engine.run("rm", container)
        s.ok()
        healthy(container)
        ensure(engine.run("inspect", container, "--format", "{{.Id}}") != old, f"{container} is a new container")

    # Spaces, quotes and backslashes, around a part that is this run's alone.
    mark = secret(secrets.token_hex(12))
    password = secret(f""" p "double" 'single' back\\slash\\n $HOME {mark} """.strip())

    s, db = made("postgres", "db", case.port + 1, password, dataVolume="pgdata", password="pg-password")
    healthy(db)
    ensure(ask(db, PSQL, password, "create table kept as select 42 as n")[0] == 0, "Postgres accepts the password")
    for wrong in ("wrong", ""):
        ensure(ask(db, PSQL, wrong, "select 1")[0] != 0, "Postgres refuses a wrong password", repr(wrong))
    unseen(db, mark)
    recreated(s, db)
    ensure(ask(db, PSQL, password, "select n from kept") == (0, "42"), "Postgres keeps its data in a new container")

    s, redis = made("redis", "redis", case.port + 2, password, dataVolume="redisdata", password="redis-password")
    healthy(redis)
    ensure(ask(redis, REDIS, password, "set", "kept", "42") == (0, "OK"), "Redis accepts the password")
    for wrong in ("wrong", ""):
        # redis-cli may exit 0 on a refusal, so the answer is what counts.
        ensure(ask(redis, REDIS, wrong, "get", "kept")[1] != "42", "Redis refuses a wrong password", repr(wrong))
    ensure(engine.run("exec", redis, "cat", "/proc/1/comm") == "redis-server", "Redis is process 1")
    unseen(redis, mark)
    recreated(s, redis)
    ensure(ask(redis, REDIS, password, "get", "kept") == (0, "42"), "Redis keeps its data in a new container")

    image = "docker.io/library/nginx:1"
    made("web", "web", case.port + 3, image=image, containerPort=80)
    wait_for(lambda: http_call("GET", f"http://127.0.0.1:{case.port + 3}/", timeout=5)[0] == 200, 90,
             "the web service to answer")


def keep(brine, stacks):
    """has Brine keep everything that it knows a stack by, for each of stacks,
    and gives the token limited to each, by the stack's name"""
    def owner(path, body):
        """JSON as the signed-in owner's browser sends it: no token may make these"""
        brine.get("/")
        status, answer, _ = http_call("POST", brine.base + path, json.dumps(body).encode(), {
            "Content-Type": "application/json", "Origin": brine.base, "X-CSRF-Token": brine._csrf}, brine._opener)
        ensure(status in (200, 201), f"POST {path}", (status, answer))

    at = {s.name: s.at for s in stacks}
    owner("/api/groups", {"name": "kept", "stacks": list(at.values())})

    def offered():
        """the stacks a webhook can name: one whose host is slow to answer is left out"""
        options = {o["stack_name"]: o for o in json.loads(brine.api("GET", "/api/webhooks/")[1])["options"]}
        return options if options.keys() >= at.keys() else None

    options = wait_for(offered, 60, "every host to answer for its stacks")
    tokens = {}
    for name in at:
        option = options[name]
        owner("/api/webhooks/triggers", {
            "name": name, "stack_id": option["stack_id"], "target_id": option["target_id"],
            "action": "plan", "enabled": True, "requests_per_minute": 6})
        status, body, _ = brine.post(f"/web/stacks/{at[name]}/update-rule", {
            "steps": "minor", "wait": "3", "days": "mon", "from": "00:00", "until": "00:00", "zone": "UTC"})
        ensure(status == 200 and "minor" in page_text(body), "saved an update rule", (status, page_text(body)[:600]))
        status, body, _ = brine.post("/settings/alerts", {
            "name": name, "kind": "webhook", "address": "https://alerts.invalid/hook",
            "kinds": "deploy_failed", "stacks": option["stack_id"]})
        ensure(status in (200, 303), "saved an alert destination", (status, page_text(body)[:600]))
        status, body, _ = brine.post("/settings/tokens", {
            "password": brine.password, "name": name, "role": "limited", "right": "read", "stack": at[name], "days": "30"})
        made = re.search(r'class="set-secret"[\s\S]*?data-copy="([^"]+)"', body)
        ensure(status == 200 and made, "made a limited token", (status, page_text(body)[:600]))
        tokens[name] = secret(made.group(1))
    return tokens


def kept(brine, tokens):
    """everything that keep made still means the stack it was made for"""
    def read(path):
        status, body = brine.api("GET", path)
        ensure(status == 200, f"GET {path}", (status, body[:600]))
        return json.loads(body)

    hosts = {s["name"]: s["host"] for s in read("/api/stacks")}
    at = {name: f"{hosts[name]}/{name}" for name in tokens}

    def listed(path, key):
        found = read(path)
        found = found if isinstance(found, list) else found[key]
        return next(x for x in found if x["name"] == "kept")

    group = listed("/api/groups", "groups")
    ensure(sorted(f"{m['host']}/{m['name']}" for m in group["stacks"]) == sorted(at.values()), "the group", group)
    hooks, alerts = read("/api/webhooks/"), read("/api/alerts")
    alerts = alerts if isinstance(alerts, list) else alerts["destinations"]
    ids = {o["stack_name"]: o["stack_id"] for o in hooks["options"]}
    for name in tokens:
        ident = ids[name]
        trigger = next(t for t in hooks["triggers"] if t["name"] == name)
        ensure(trigger["stack_id"] == ident and hooks["stack_names"][ident] == at[name], "the trigger", (trigger, hooks["stack_names"]))
        alert = next(a for a in alerts if a["name"] == name)
        ensure(alert["stacks"] == [ident], "the alert destination", alert)
        rule = read(f"/api/stacks/{at[name]}/update-rule")
        ensure(rule.get("rule") and "minor" in rule["rule"]["steps"], "the update rule", rule)
        for other in tokens:
            status, _, _ = http_call("GET", f"{brine.base}/api/stacks/{at[other]}/containers",
                                     headers={"Authorization": "Bearer " + tokens[name]})
            ensure((status == 200) == (other == name), f"the token of {name} on {at[other]}", status)


def upgrade(case):
    previous = case.options.previous_image
    if not previous:
        raise Skip("no released image to upgrade from: give --previous-image")
    case.engine.pull(previous)

    def schema_of(image):
        """the schema that a Brine gives its new stacks, as an owner's recipe names it"""
        return case.engine.run("run", "--rm", "--network", "none", image, "--print-schema")

    dual = case.engine.kind == "docker" or bool(case.options.paired)
    brine = BackupBrine(case, previous, agents=dual)
    brine.start()
    stacks, host, health = [], None, ("true", "interval = 1.s retries = 2")
    if dual:
        host = Paired(case, brine)
        host.start()
        host.pair(previous)
    for suffix, engine, hid in [("app", case.engine, None)] + ([("paired", host.engine, host.host)] if host else []):
        s = case.stack(brine, suffix, engine)
        s.build(1)
        s.create(None, host=hid, schema=schema_of(previous), health=health)
        s.ok()
        s.expect(1)
        s.seeded()
        s.write("state1")
        stacks.append((s, s.checksums(), engine.run("inspect", f"{s.name}_app", "--format", "{{.Id}}")))
    if not host:
        case.say("pairing not covered: it needs a second engine")
    tokens = keep(brine, [s for s, _, _ in stacks])

    brine.replace(case.options.image)
    if host:
        wait_for(host.connected, 120, "the released agent to connect to the new Brine", every=2)
    for s, data, container in stacks:
        ensure(brine.api("GET", f"/api/stacks/{s.at}")[0] == 200, "the stack is still there")
        ensure(s.succeeded_in_history(), "its history is still there", s.history()[:500])
        ensure(s.engine.run("inspect", f"{s.name}_app", "--format", "{{.Id}}") == container,
               "upgrading Brine recreated nothing")
        ensure(s.checksums() == data, "upgrading Brine changed no data")
    kept(brine, tokens)
    if host:
        host.upgrade_agent(case.options.image)
    for s, data, container in stacks:
        # As it was, and then naming the schema inside the new Brine.
        for schema in dict.fromkeys((schema_of(previous), schema_of(case.options.image))):
            s.put(schema=schema, health=health)
            plan = s.plan()
            ensure("data-host-nothing" in plan["html"], f"the recipe with {schema} changes nothing", plan["text"][:1200])
            s.ok()
            now = s.engine.run("inspect", f"{s.name}_app", "--format", "{{.Id}}")
            ensure(now == container and s.on(1) and s.checksums() == data, "deploying it recreated no container", (now, s.service()))
        s.build(2, writes=False)
        s.ok()
        s.expect(2)
        ensure(s.checksums() == data, "the first deploy after the upgrade keeps the data")


class BackupBrine(Brine):
    """Brine with webhooks, which update rules need."""

    def run_args(self):
        return super().run_args() + ["--webhooks-enabled"]


def half_a_day_away():
    """a time that a schedule has not come to while a case runs"""
    return time.strftime("%H:%M", time.gmtime(time.time() + 12 * 3600))


def save_now(brine, s):
    """"Backup" of a stack's data by its recipe, and the request once it ended"""
    def asked():
        status, body = brine.api("POST", f"/api/stacks/{s.at}/backup")
        ensure(status in (202, 409), "Backup", (status, body))
        # Just deployed, or a host not ready yet: nothing was sent, so ask again.
        return status == 202 and json.loads(body)["request_id"]
    request = wait_for(asked, 300, "the host to be ready to back up")

    def ended():
        status, body = brine.api("GET", f"/api/stacks/{s.at}/requests/{request}")
        got = json.loads(body) if status == 200 else {}
        return got if got.get("state") == "ended" else None
    return wait_for(ended, 180, "the save to end")


def back_up_by_routine(brine, s):
    """a routine that backs the stack up, planned and started, and its item once the run ended"""
    def ask(method, path, body, want):
        status, text = brine.api(method, path, body)
        ensure(status == want, f"{method} {path}", (status, text))
        return json.loads(text)

    routine = ask("POST", "/api/routines", {"name": "nightly", "steps": [{"action": "backup", "on": [s.at]}]}, 200)
    path = "/api/routines/" + routine["id"]

    def latest(state):
        found = ask("GET", path, None, 200)["runs"][0]
        return found["state"] != state and found

    def ran():
        run = ask("POST", path + "/plan", None, 202)["run"]
        planned = wait_for(lambda: latest("planning"), 60, "the run to be planned")
        ensure(planned["state"] == "planned", "the backup is planned", planned)
        ask("POST", path + "/start", {"run": run}, 202)
        item = wait_for(lambda: latest("running"), 180, "the run to end")["items"][0]
        # A host that was not ready was sent nothing, so ask again.
        return not item.get("reason", "").startswith("host_not_ready") and item
    return wait_for(ran, 300, "the host to be ready for the run")


def backup(case):
    """a stack's backup job, chosen on its tab: "Backup", a failure, and Brine restarted in the middle"""
    brine = BackupBrine(case, case.options.image)
    brine.start()
    script = ("echo run >> /ctl/runs; [ ! -f /ctl/fail ] || exit 3; "
              "if [ -f /ctl/slow ]; then sleep 40; echo ended >> /ctl/slow-ended; fi; "
              "cp /data/blob /ctl/blob.tmp && mv /ctl/blob.tmp /ctl/backup")
    jobs = (f'jobs {{ ["backup"] {{ image = "{BUSYBOX}"; trigger = "manual" '
            f'schedule {{ at = "{half_a_day_away()}"; zone = "UTC" }} '
            f'command {{ "sh"; "-c"; "{script}" }} mounts {{ {mount("data")} {mount("ctl")} }} }} }}')
    s, _ = deployed(case, brine, jobs=jobs)

    def choose(job):
        status, body, _ = brine.post(f"/web/stacks/{s.at}/backups/job", {"job": job})
        return status, page_text(body)

    status, text = choose("missing")
    ensure(status == 400 and 'The stack has no job "missing".' in text, "another job is refused", (status, text[:600]))
    # Brine reads the schedule once the deploy has ended.
    wait_for(lambda: choose("backup")[0] == 200, 90, "the scheduled job to be chosen")
    status, body = brine.api("GET", f"/api/stacks/{s.at}/backup")
    ensure(status == 200 and json.loads(body)["backup_job"] == "backup", "the API says which job", (status, body))

    def runs():
        return len(s.in_volume("ctl", "cat /d/runs 2>/dev/null || true").splitlines())

    def back_up():
        """"Backup", and the ID of the run it started"""
        before = {r["id"] for r in runs_of(s, "backup")}

        def asked():
            status, body = brine.api("POST", f"/api/stacks/{s.at}/backup")
            ensure(status in (202, 409), "Backup", (status, body))
            return status == 202
        wait_for(asked, 300, "the host to be ready to back up")
        return wait_for(lambda: next((r["id"] for r in runs_of(s, "backup") if r["id"] not in before), None),
                        60, "the run to be listed")

    run = ended_run(s, "backup", back_up())
    ensure(run["state"] == "succeeded", "the backup succeeds", run)
    ensure(s.in_volume("ctl", "sha256sum < /d/backup") == s.in_volume("data", "sha256sum < /d/blob"),
           "the file holds the data")

    s.in_volume("ctl", "rm /d/backup", write=True)
    step = back_up_by_routine(brine, s)
    ensure(step["state"] == "succeeded" and s.in_volume("ctl", "ls /d/backup"), "a routine waits for the job to end", step)

    s.in_volume("ctl", "rm /d/backup", write=True)
    s.mode("fail", "1")
    run = ended_run(s, "backup", back_up())
    ensure(run["state"] == "failed", "a failing job is failed", run)
    ensure(not s.in_volume("ctl", "ls /d/backup 2>/dev/null || true"), "a failed run leaves no backup", run)
    s.mode("fail")

    s.mode("slow", "1")
    started = runs()
    slow = back_up()
    wait_for(lambda: runs() > started, 60, "the job to start")
    brine.kill()
    brine.resume()
    run = ended_run(s, "backup", slow)
    ensure(run["state"] == "succeeded", "the run ends although Brine restarted", run)
    ensure(runs() == started + 1, "nothing was sent again", (runs(), runs_of(s, "backup")))


def save_recipe(s, note="1", app_extra="", db_extra=""):
    """three services: app stops while its data is saved, and its save fails
    while /ctl/fail is there; db runs on; web has no snapshot block"""
    def snapshot(mounts, script, extra=""):
        return f'''snapshot {{
      image = "{BUSYBOX}"{extra}
      save {{ "sh"; "-c"; #"""
{script}"""# }}
      restore = save
      mounts {{ {mounts} }}
      keep {{ count = 5 }}
    }}'''
    app, db = f'{mount("data")} {mount("ctl")}', mount("db", "/data")
    app_snapshot = snapshot(f'{app} {mount("bak")}', "[ ! -f /ctl/fail ] || exit 3\n" + SNAPSHOT_SCRIPT, app_extra)
    db_snapshot = snapshot(f'{db} {mount("dbbak", "/bak")}', SNAPSHOT_SCRIPT, '\n      saveWhile = "running"' + db_extra)
    same = 'pullPolicy = "never"; stopGracePeriod = 1.s'
    return f'''amends "dill.pkl"

name = "{s.name}"
engine = "{s.engine.kind}"
volumes {{ ["data"] {{}} ["bak"] {{}} ["db"] {{}} ["dbbak"] {{}} ["ctl"] {{}} }}
services {{
  ["app"] {{
    image = "{s.image}"; {same}
    environment {{ ["NOTE"] = "{note}" }}
    mounts {{ {app} }}
    {app_snapshot}
  }}
  ["db"] {{
    image = "{s.image}"; {same}
    mounts {{ {db} }}
    {db_snapshot}
  }}
  ["web"] {{ image = "{BUSYBOX}"; {same}; command {{ "sleep"; "100000" }} }}
}}
'''


def save(case):
    """"Backup" of a stack whose data is saved by schedule: what stops, what is saved, and when nothing is sent"""
    case.engine.pull(BUSYBOX)
    brine = BackupBrine(case, case.options.image)
    brine.start()
    s = case.stack(brine)
    for volume in ("db", "dbbak"):  # the harness removes the others
        case.note("volume", f"{s.name}_{volume}")
    s.build(1)
    status, body = brine.api("POST", "/api/stacks", {"name": s.name, "pkl_content": save_recipe(s)})
    ensure(status == 201, "created the stack", (status, body))
    s.schema(case.options.dill_pkl)
    s.ok()
    s.expect(1)
    s.seeded()
    wait_for(lambda: s.in_volume("db", "cat /d/value 2>/dev/null || true") == "seed", 60, "db's seed")
    s.write("state1")
    s.in_volume("db", "echo state1 > /d/value; head -c 200000 /dev/urandom > /d/blob", write=True)
    data, db = s.checksums(), s.checksums("db")

    def containers():
        """[id, state, start time] of each service's container"""
        return {name: s.engine.run("inspect", f"{s.name}_{name}", "--format",
                                   "{{.Id}} {{.State.Status}} {{.State.StartedAt}}").split(" ", 2)
                for name in ("app", "db", "web")}

    def scheduled():
        """(service, id) of each scheduled snapshot that was saved, newest or not"""
        return [(x["service"], x["id"]) for x in s.snapshots() if x.get("kind") == "scheduled" and x["state"] == "saved"]

    def backup_ends(outcome, reason=""):
        got = save_now(brine, s)
        ensure(got["outcome"] == outcome and (not reason or got.get("reason") == reason),
               f"the backup ends {outcome} {reason}", got)

    def refused(words):
        status, body = brine.api("POST", f"/api/stacks/{s.at}/backup")
        ensure(status == 409 and words in body, "the backup is refused", (status, body))

    def saves():
        """a backup that succeeds: app alone is stopped, and it is started again"""
        before = containers()
        backup_ends("success")
        after = containers()
        ensure([c[:2] for c in after.values()] == [c[:2] for c in before.values()]
               and all(c[1] == "running" for c in after.values()), "the same containers run", (before, after))
        ensure(after["app"] != before["app"], "app was stopped and started again", (before, after))
        ensure(after["db"] == before["db"] and after["web"] == before["web"], "db and web never stopped", (before, after))

    before = containers()
    schedule = f'\n      schedule {{ at = "{half_a_day_away()}"; zone = "UTC" }}'
    scheduled_recipe = save_recipe(s, app_extra=schedule)
    status, body = brine.api("PUT", f"/api/stacks/{s.at}", {"pkl_content": scheduled_recipe})
    ensure(status == 200, "saved a schedule of app's data", (status, body))
    s.reviewed()
    after = containers()
    ensure([c[:2] for c in after.values()] == [c[:2] for c in before.values()] and not s.snapshots(),
           "a deployed schedule keeps the containers and saves nothing", (before, after, s.snapshots()))

    saves()
    first = scheduled()
    ensure(sorted(service for service, _ in first) == ["app", "db"], "app and db have a scheduled snapshot", s.snapshots())
    first = dict(first)
    ensure(s.checksums("bak", first["app"]) == data and s.checksums("dbbak", first["db"]) == db, "they hold the data")

    status, body = brine.api("PUT", f"/api/stacks/{s.at}", {"pkl_content": save_recipe(s, "2", app_extra=schedule)})
    ensure(status == 200, "saved the stack's recipe", (status, body))
    saves()
    note = s.engine.run("exec", f"{s.name}_app", "printenv", "NOTE")
    ensure(note == "1", "the saved file did not go live", note)

    s.write("state2")
    s.reviewed(restore=f"app:{first['app']}")
    wait_for(lambda: s.checksums() == data, 60, "the data of the scheduled snapshot to be back")
    s.expect(1)

    status, body, _ = brine.post(f"/stacks/{s.at}/variables", {"name": "E2E", "value": "changed", "action": "save"})
    ensure(status == 200, "saved a variable", (status, page_text(body)[:300]))
    before = containers()
    refused("Deploy the stack: its variables changed.")
    ensure(containers() == before, "the refusal stops nothing", (before, containers()))
    s.ok()
    saves()

    had = set(scheduled())
    step = back_up_by_routine(brine, s)
    ensure(step["state"] == "succeeded" and set(scheduled()) - had, "a routine saves the data", (step, s.snapshots()))

    s.ok("stop")
    before = containers()
    ensure(not any(c[1] == "running" for c in before.values()), "the stack is stopped", before)
    refused("Nothing was started.")
    ensure(containers() == before, "nothing starts", (before, containers()))

    s.ok("start")
    s.mode("fail", "1")
    before, saved = containers(), scheduled()
    backup_ends("failure", "execution_failed")
    after = containers()
    ensure(after["app"][:2] == before["app"][:2] and after["app"] != before["app"], "app runs again", (before, after))
    ensure([x for x in scheduled() if x[0] == "app"] == [x for x in saved if x[0] == "app"],
           "the failed save made no snapshot of app", s.snapshots())


def routines(case):
    """a routine restarts, then updates, two stacks through their own requests; Stop all stops them and Bring back starts them"""
    brine = brine_of(case)
    one, _ = deployed(case, brine, suffix="one")
    two, _ = deployed(case, brine, suffix="two")
    data = one.checksums(), two.checksums()

    def ask(method, path, body, want):
        status, text = brine.api(method, path, body)
        ensure(status == want, f"{method} {path}", (status, text))
        return json.loads(text)

    def saved(action):
        return {"name": "both", "steps": [{"action": action, "on": [one.at, two.at]}]}

    routine = ask("POST", "/api/routines", saved("restart"), 200)
    path = "/api/routines/" + routine["id"]

    def latest(state):
        found = ask("GET", path, None, 200)["runs"][0]
        return found["state"] != state and found

    def plan():
        run = ask("POST", path + "/plan", None, 202)["run"]
        planned = wait_for(lambda: latest("planning"), 300, "the run to be planned")
        # A busy engine may not answer in time: plan again, as the run says.
        if any(item.get("reason", "").startswith("host_not_ready") for item in planned["items"]):
            return None
        ensure(planned["state"] == "planned", "every stack is planned", planned)
        return run

    sent = [0, 0]  # how often each stack's item succeeded, over every time asked

    def go():
        def ran():
            run = wait_for(plan, 600, "the engine to answer the plan")
            ask("POST", path + "/start", {"run": run}, 202)
            done = wait_for(lambda: latest("running"), 600, "the run to end")
            for i, item in enumerate(done["items"]):
                sent[i] += item["state"] == "succeeded"
            # As op does: a host that was not ready was sent nothing, so ask again.
            if done["state"] == "failed" and any(
                    item["state"] == "refused" and item.get("reason", "").startswith("host_not_ready")
                    for item in done["items"]):
                return None
            ensure(done["state"] == "done", "the run succeeds", done)
            return [item["state"] for item in done["items"]]
        return wait_for(ran, 900, "the host to be ready for the run")

    starts = one.starts(), two.starts()
    ensure(go() == ["succeeded", "succeeded"], "both restarted")
    # A run that was asked again restarted again the stacks it had reached.
    restarted = starts[0] + sent[0], starts[1] + sent[1]
    wait_for(lambda: (one.starts(), two.starts()) == restarted, 60, "one more start for each restart")
    ask("PUT", path, {"version": routine["version"], **saved("update")}, 200)
    one.build(2, writes=False)
    ensure(go() == ["succeeded", "up_to_date"], "only the stack with a newer image is sent")
    one.expect(2)
    two.expect(1)
    ensure((one.checksums(), two.checksums()) == data, "a routine changes no data")

    # Stop all and Bring back, with two the foundation of one. Brine writes this
    # host by its own name.
    def names(stacks):
        return sorted(at.split("/")[-1] for at in stacks)

    status, answer, _ = brine.post("/settings/foundations", {"stack": [two.at]})
    ensure(status == 200, "POST /settings/foundations", (status, page_text(answer)[:300]))
    first = ask("GET", "/api/foundations", None, 200)["stacks"]
    ensure(names(first) == [two.name], "two is the one foundation", first)

    def kept():
        got = ask("GET", "/api/hosts/local", None, 200)["maintenance"]
        return got["run"]["state"] != "running" and got

    stopped = ask("POST", "/api/hosts/local/stop-all", None, 202)
    ensure(stopped["stops"] == [one.name, two.name], "the foundation is stopped last", stopped)
    done = wait_for(kept, 600, "Stop all to end")
    ensure(done["run"]["state"] == "done" and names(done["stopped"]) == sorted([one.name, two.name]), "Stop all succeeds", done)
    ensure(not one.running() and not two.running(), "both stacks are stopped", (one.service(), two.service()))
    ensure(case.engine.run("inspect", brine.name, "--format", "{{.State.Running}}") == "true", "Brine itself still runs")

    ask("POST", "/api/hosts/local/bring-back", None, 202)
    done = wait_for(kept, 600, "Bring back to end")
    ensure(done["run"]["state"] == "done" and not done["stopped"], "Bring back succeeds", done)
    ensure([item["stack"] for item in done["run"]["items"]] == [two.name, one.name], "the foundation is started first", done)
    wait_for(lambda: one.running() and two.running(), 60, "both stacks to run")

    def started_at(s):
        text = s.engine.run("inspect", f"{s.name}_app", "--format", "{{.State.StartedAt}}")
        seconds, part = re.match(r"([\d-]+[ T][\d:]+)(\.\d+)?", text).groups()
        return seconds, float(part or 0)

    ensure(started_at(two) < started_at(one), "the foundation ran before the other started", (started_at(two), started_at(one)))


class RuleBrine(BackupBrine):
    """It publishes a registry that runs in its network, so that localhost:PORT
    is that registry for the engine and for Brine's own check alike."""

    def run_args(self):
        port = self.case.options.port_base + RULE_PORT
        args = super().run_args()
        return args[:1] + ["-p", f"127.0.0.1:{port}:{port}"] + args[1:]


def rule(case):
    """a stack's rule updates it to a later tag, and takes a bad one back with its recipe"""
    engine, port = case.engine, case.options.port_base + RULE_PORT
    brine = RuleBrine(case, case.options.image)
    brine.start()
    registry = case.note("container", case.prefix + "-registry")
    engine.pull(REGISTRY)
    engine.run("run", "-d", "--name", registry, "--network", "container:" + brine.name,
               "-e", f"REGISTRY_HTTP_ADDR=0.0.0.0:{port}", REGISTRY)
    s = case.stack(brine)
    refs = {v: f"localhost:{port}/{s.name}:1.{v - 1}.0" for v in (1, 2, 3)}

    def release(version, **build):
        """only the registry has it"""
        s.build(version, refs[version], **build)
        push = ["push", "-q"] + (["--tls-verify=false"] if engine.kind == "podman" else []) + [refs[version]]
        wait_for(lambda: engine.succeeds(*push), 60, "the registry")
        engine.run("rmi", refs[version])

    def in_recipe():
        status, body = brine.api("GET", f"/api/stacks/{s.at}/files/compose.pkl")
        ensure(status == 200, "read the recipe", (status, body))
        return [v for v, ref in refs.items() if ref in body]

    def check(version):
        status, body = brine.api("POST", f"/api/stacks/{s.at}/updates")
        ensure(status == 200 and refs[version].rsplit(":", 1)[1] in body, f"the check finds v{version}", (status, body))

    release(1)
    s.create(case.options.dill_pkl, image=refs[1], pull="missing", health=("test ! -f /tmp/bad", "interval = 1.s retries = 2"))
    s.ok()
    s.expect(1)
    s.seeded()
    s.write("state1")
    data = s.checksums()
    def save_rule(wait):
        status, body, _ = brine.post(f"/web/stacks/{s.at}/update-rule", {
            "steps": "minor", "wait": wait, "days": ["mon", "tue", "wed", "thu", "fri", "sat", "sun"],
            "from": "00:00", "until": "00:00", "zone": "UTC"})
        ensure(status == 200 and "minor; every day" in page_text(body), "saved the rule", (status, page_text(body)[:600]))

    save_rule("3")
    release(2, writes=False)
    check(2)
    status, body = brine.api("GET", f"/api/stacks/{s.at}/update-rule")
    ensure(status == 200 and [w["image"] for w in json.loads(body)["waiting"]] == [refs[2]], "v2 waits", (status, body))
    # As if it had been first seen years ago.
    brine.kill()
    engine.run("run", "--rm", "-v", f"{brine.data}:/d", BUSYBOX, "sed", "-i",
               's/"first":"[0-9]\\{4\\}/"first":"2020/g', "/d/update-checks.json")
    brine.resume()
    engine.run("restart", registry)  # it has Brine's network, which was remade
    s.expect(2, 240)
    wait_for(lambda: f"Updates of {s.name}" in s.history(), 60, "History to name the rule")
    ensure(in_recipe() == [2] and s.checksums() == data, "the recipe holds the later tag and the data is as it was", in_recipe())

    save_rule("0")
    release(3, writes=False, extra="touch /tmp/bad; ")
    check(3)
    starts = s.starts()
    wait_for(lambda: s.starts() > starts, 240, "the bad version to start")
    wait_for(lambda: s.on(2) and in_recipe() == [2], 120, "the containers and the recipe to be back")
    ensure(s.checksums() == data, "the rollback leaves the data as it was")
    # The queue looks once a minute, and the check still finds the bad version.
    check(3)
    starts = s.starts()
    time.sleep(130)
    ensure(s.on(2) and s.starts() == starts and in_recipe() == [2], "the bad version is not tried again", (s.service(), s.starts(), starts))
    engine.run("rm", "-f", "-v", registry)  # Podman removes it before the container whose network it has


POSTGRES = "docker.io/library/postgres:17-alpine"


def move_review(brine, at, ask):
    """The page of a review of a move, asked for again while an engine is too busy to answer"""
    def reviewed():
        ask()
        page = wait_for(lambda: (lambda b: b if 'id="move-reviewed"' in b else None)(brine.get(f"/stacks/{at}/move")), 120, "the review")
        return None if "review the move again" in page_text(page) else page
    return wait_for(reviewed, 180, "a review that both hosts answer")


def move_start(brine, stack, ask):
    """Reviews a move and starts it, both again while an engine is too busy to answer"""
    def started():
        page = move_review(brine, stack.at, ask)
        review = re.search(r'name="review" value="([^"]+)"', page)
        ensure(review, "the review offers to move", page_text(page)[:1500])
        status, body, _ = brine.post(f"/web/stacks/{stack.at}/move/start", {"review": review.group(1), "confirm": stack.name})
        said = page_text(body)
        if status == 409 and "review the move again once it does" in said:
            return False
        ensure(status == 200, "start is accepted", (status, said[said.find("to another host"):][:900]))
        return True
    wait_for(started, 180, "the move to start")


def move(case):
    """a database moves to the paired host and back, with Brine killed while it copies"""
    # Secret files need a rootful engine.
    files = case.engine.kind == "docker"
    brine = (SecretsBrine if files else Brine)(case, case.options.image, agents=True)
    host = Paired(case, brine)  # skips where there is no second engine
    brine.start()
    host.start()
    host.beside_its_stacks()
    host.pair(case.options.image)
    case.engine.pull(POSTGRES)
    case.engine.copy_images(host.engine, [POSTGRES])
    # The same stack, as each engine has it.
    old, new = case.stack(brine), case.stack(brine, engine=host.engine)
    recipe = f'''amends "dill.pkl"

name = "{old.name}"
engine = "{case.engine.kind}"
volumes {{ ["data"] {{}} ["bak"] {{}} }}
services {{
  ["app"] {{
    image = "{POSTGRES}"
    pullPolicy = "never"
    restart = "no"
    environment {{ ["POSTGRES_HOST_AUTH_METHOD"] = "trust" }}
    mounts {{
      {mount("data", "/var/lib/postgresql/data")}
      {mount("bak")}
    }}
  }}
}}
'''
    status, body = brine.api("POST", "/api/stacks", {"name": old.name, "pkl_content": recipe})
    ensure(status == 201, "created the stack", (status, body))
    old.schema(case.options.dill_pkl)

    def sql(s, query):
        return s.engine.run("exec", f"{s.name}_app", "psql", "-h", "127.0.0.1", "-U", "postgres", "-v", "ON_ERROR_STOP=1", "-tAc", query)

    def serves(s):
        wait_for(lambda: s.running() and s.engine.succeeds("exec", f"{s.name}_app", "psql", "-h", "127.0.0.1", "-U", "postgres", "-c", "select 1"),
                 90, f"the database on {s.engine.kind}")

    def post(action, **form):
        status, body, _ = brine.post(f"/web/stacks/{old.at}/move/{action}", form)
        ensure(status == 200, f"{action} is accepted", (status, page_text(body)[:600]))

    def last():
        return json.loads(brine.api("GET", f"/api/stacks/{old.at}/move")[1])

    def ends(state):
        wait_for(lambda: last()["state"] == state or last().get("waits_for_person"), 300, f"the move to be {state}", every=0.5)
        ensure(last()["state"] == state, f"the move is {state}", last())

    def target(at):
        status, body, _ = brine.post(f"/web/stacks/{old.at}/host", {"host": at})
        ensure(status in (200, 204), "changed the target", (status, page_text(body)[:300]))
        old.host = at or "local"
        page = brine.get(f"/stacks/{old.at}")
        ensure(re.search(rf'<option value="{at}" selected', page), "the page shows the new target")

    old.ok()
    serves(old)
    sql(old, "create table notes as select i, md5(i::text) as words from generate_series(1, 200000) i")
    content = "select count(*), md5(string_agg(words, '' order by i)) from notes"
    want = sql(old, content)
    old.in_volume("bak", "head -c 400000000 /dev/urandom > /d/blob", write=True)
    blob = old.checksums("bak")

    move_start(brine, old, lambda: post("review", host=host.host))

    def copies(now):  # the survey before it reports bytes too
        return now["state"] != "moving" or now["step"] == "copy" and now.get("bytes")

    wait_for(lambda: copies(last()), 120, "the copy to go on", every=0.1)
    ensure(last()["step"] == "copy", "it copies", last())
    ensure(old.op()["outcome"] != "success" and not old.containers(), "a deploy is refused while it moves")
    brine.kill()
    brine.resume()
    ends("done")
    old.host = new.host = host.host
    ensure(not old.containers() and not new.containers(), "neither host has started it")

    # A new stack of the name on the old host gets nowhere near what stayed there.
    twin = case.stack(brine)
    status, body = brine.api("POST", "/api/stacks", {"name": twin.name, "pkl_content": recipe})
    ensure(status == 201, "made a stack of the name on the old host", (status, body))
    twin.schema(case.options.dill_pkl)
    answer = twin.op()
    ensure(answer["outcome"] != "success" and "stack_moving" in answer["raw"], "it does not start", answer["raw"])
    review = twin.plan(action="teardown", volumes="delete")
    ensure(not review["request"] and "mov" in review["text"], "deleting data is refused", review["text"][:900])
    twin.op("down")  # it keeps volumes, so it needs no refusal
    def ask():
        status, body, _ = brine.post(f"/web/stacks/{twin.at}/move/review", {"host": host.host})
        ensure(status == 200, "asked for a review of it", (status, page_text(body)[:600]))

    reviewed = move_review(brine, twin.at, ask)
    ensure('id="move-start"' not in reviewed, "it cannot be moved", page_text(reviewed)[:900])
    ensure("data-move-old-data" in reviewed, "ending the move says what it hands over", page_text(reviewed)[:1500])
    ensure(old.checksums("bak") == blob and not old.containers(), "the old copy is as it was")
    status, body = brine.api("DELETE", f"/api/stacks/{twin.at}", {"remove_containers": False})
    ensure(status == 204, "removed its record", (status, body))

    target("")  # this machine
    answer = old.op()
    ensure(not old.containers() and not new.containers() and "stack_moving" in answer["raw"], "the old host does not start it", answer["raw"])
    target(host.host)
    new.ok()
    serves(new)
    ensure(sql(new, content) == want, "the database has every row on the new host")
    ensure(new.checksums("bak") == blob and old.checksums("bak") == blob, "both hosts have the file")
    sql(new, "insert into notes values (0, 'new')")

    post("return", move=last()["id"], confirm=old.name)
    ends("returned")
    old.host = "local"
    ensure(not old.containers() and not new.containers(), "it is down on both")
    old.ok()
    serves(old)
    ensure(sql(old, content) == want, "the old copy is as it was")
    ensure(new.checksums("bak") == blob, "the new host keeps its data")
    if files:
        secret_left_behind(case, brine, host)


def secret_left_behind(case, brine, host):
    """a new stack of the name on the old host does not get a moved stack's secret files"""
    case.engine.pull(BUSYBOX)
    moved, twin = case.stack(brine, "vault"), case.stack(brine, "vault")
    recipe = f'''amends "dill.pkl"

name = "{moved.name}"
engine = "{case.engine.kind}"
secrets {{ "pw" }}
services {{
  ["app"] {{
    image = "{BUSYBOX}"
    pullPolicy = "never"
    command {{ "sleep"; "3600" }}
    secrets {{ ["pw"] {{ target = "/run/secrets/pw" }} }}
  }}
}}
'''

    def make(s):
        status, body = brine.api("POST", "/api/stacks", {"name": s.name, "pkl_content": recipe})
        ensure(status == 201, f"created {s.name}", (status, body))
        s.schema(case.options.dill_pkl)

    def kept_file():
        return case.engine.run("run", "--rm", "-v", f"{brine.volume}:/s:ro", BUSYBOX, "sh", "-c",
                               f"test ! -e /s/{moved.name}/pw || cat /s/{moved.name}/pw")

    make(moved)
    value = secret(secrets.token_hex(12))
    status, body, _ = brine.post(f"/stacks/{moved.at}/managed-secrets/typed",
                                 {"action": "save", "name": "pw", "revision": "0", "value": value})
    ensure(status == 200 and kept_file() == value, "typed the secret", (status, page_text(body)[:600]))
    moved.ok()

    def post(at, action, **form):
        status, body, _ = brine.post(f"/web/stacks/{at}/move/{action}", form)
        ensure(status == 200, f"{action} is accepted", (status, page_text(body)[:600]))

    def review(at):
        return move_review(brine, at, lambda: post(at, "review", host=host.host))

    move_start(brine, moved, lambda: post(moved.at, "review", host=host.host))

    def last():
        return json.loads(brine.api("GET", f"/api/stacks/{moved.at}/move")[1])
    wait_for(lambda: last()["state"] == "done" or last().get("waits_for_person"), 120, "the move to be done", every=0.5)
    ensure(last()["state"] == "done", "the move is done", last())
    moved.host = host.host
    ensure(kept_file() == value, "the old copy keeps its secret file")

    make(twin)
    plan = twin.plan()
    ensure(not plan["request"] and "moved off this host" in plan["text"], "the new stack is refused the file", plan["text"][:900])
    ensure(kept_file() == value, "it is as it was")
    page = review(twin.at)
    marked = re.search(r'move/unmark"[\s\S]*?name="host" value="([^"]+)"', page)
    ensure(marked, "the review offers to end the move", page_text(page)[:1500])
    post(twin.at, "unmark", host=marked.group(1), confirm=twin.name)
    plan = twin.plan()
    ensure(kept_file() == "", "once the move is ended the file is removed before the new stack's plan", plan["text"][:900])
    ensure(not plan["request"] or not twin.containers(), "and it does not start with it")
    answer = twin.op()
    ensure(answer["outcome"] != "success" and not twin.containers(), "it does not start without a value of its own", answer["raw"])


# Name, function. The order is the order they start in: the slowest first.
# What the cases are about. A workflow runs each feature in a job of its own; more
# cases at once on one engine take as long, and start to fail for want of processors.
FEATURES = {
    "deploys": {
        "git": git,
        "rule": rule,
        "remade": remade,
        "upgrade": upgrade,
        "recipes": recipes,
        "routines": routines,
        "paired": paired,
        "alerts": alerts,
        "update": update,
        "deploy": deploy,
    },
    "jobs": {
        "scheduled": scheduled,
        "saves-scheduled": saves_scheduled,
        "job": job,
        "meets": meets,
        "waits": waits,
        "job-away": job_away,
    },
    "data": {
        "failed-restore": failed_restore,
        "move": move,
        "remove": remove,
        "shared": shared,
        "killed-restore": killed_restore,
        "goback": goback,
        "snapshot": snapshot,
        "backup": backup,
        "save": save,
        "recover": recover,
        "rollback": rollback,
    },
}
CASES = {name: case for cases in FEATURES.values() for name, case in cases.items()}
