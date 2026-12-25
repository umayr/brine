#!/usr/bin/env python3
"""Run Brine's end-to-end cases against one engine that you name.

    python3 tests/e2e/run.py --docker-context NAME [case ...]
    python3 tests/e2e/run.py --podman-socket unix:///run/user/1000/podman/podman.sock [case ...]

Exit status: 0 when no case failed (skipped cases are listed as skipped), 1
when one failed, 2 when the run was refused or could not be prepared."""

import argparse
import concurrent.futures
import json
import os
import re
import secrets
import subprocess
import sys
import tempfile
import time
import traceback

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from cases import CASES  # noqa: E402
from harness import BUSYBOX, Case, Refused, Skip, open_engine, redact  # noqa: E402

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
RELEASE_IMAGE = "ghcr.io/umayr/brine"


def parse(argv):
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("cases", nargs="*", metavar="case", help="default: all. One of: " + ", ".join(CASES))
    p.add_argument("--docker-context")
    p.add_argument("--podman-socket")
    p.add_argument("--paired-podman-socket", help="a second Podman engine for the paired agent, e.g. rootless beside rootful")
    p.add_argument("--image", help="Brine image under test, already on the engine (default: build this checkout)")
    p.add_argument("--previous-image", help="released image to upgrade from (default: the newest v*.*.* tag's)")
    p.add_argument("--dill-pkl", help="dill.pkl of the image under test (default: this checkout's)")
    p.add_argument("--previous-dill-pkl", help="dill.pkl of the released image's Dill (default: asked of git and go)")
    p.add_argument("--logs", default=None, help="folder for the logs (default: a new temporary one)")
    p.add_argument("--jobs", type=int, default=3, help="cases run side by side")
    # Below Linux's ports for outgoing connections (32768 up), which can be taken.
    p.add_argument("--port-base", type=int, default=int(os.environ.get("BRINE_TEST_PORT_BASE") or 22000))
    args = p.parse_args(argv)
    unknown = [c for c in args.cases if c not in CASES]
    if unknown:
        p.error("no such case: " + ", ".join(unknown))
    return args


def output(*argv):
    return subprocess.run(argv, cwd=ROOT, stdin=subprocess.DEVNULL, capture_output=True, text=True, check=True, timeout=600).stdout.strip()


def dill_pkl():
    return os.path.join(ROOT, "dill", "dill.pkl")


def released_dill_pkl(tag, folder):
    """dill.pkl of the Dill in a release: a Go module of its own before v0.32.0"""
    found = re.search(r"github\.com/umayr/dill (\S+)", output("git", "show", f"{tag}:go.mod"))
    if found:
        module = json.loads(output("go", "mod", "download", "-json", "github.com/umayr/dill@" + found.group(1)))
        return os.path.join(module["Dir"], "dill.pkl")
    path = os.path.join(folder, f"dill-{tag}.pkl")
    with open(path, "w") as f:
        f.write(output("git", "show", f"{tag}:dill/dill.pkl") + "\n")
    return path


def newest_release(tags):
    return next((t for t in tags.split() if re.fullmatch(r"v\d+\.\d+\.\d+", t)), None)


def markers(engine):
    """the volumes by which a Dill state folder claims an engine"""
    return set(engine.lines("volume", "ls", "-q", "--filter", "label=dill.state-marker"))


def previous_release(args):
    """fills in the released image and its schema; leaves both unset when unknown"""
    tag = None
    if not args.previous_image:
        # Not the tag this very commit is being released as: its image comes later.
        tag = newest_release(output("git", "tag", "--sort=-v:refname", "--no-contains", "HEAD"))
        if not tag:
            return
        args.previous_image = f"{RELEASE_IMAGE}:{tag}"
    if not args.previous_dill_pkl:
        tag = tag or newest_release(args.previous_image.rsplit(":", 1)[-1])
        if not tag:
            raise Refused("--previous-image needs --previous-dill-pkl when its tag is not a release")
        args.previous_dill_pkl = released_dill_pkl(tag, args.logs)


def run_case(name, engine, run_id, index, args):
    case = Case(name, engine, run_id, args.port_base + 10 * (index + 1), args)
    started = time.monotonic()
    print(f"started {name}", flush=True)
    state, why = "passed", ""
    try:
        CASES[name](case)
    except Skip as e:
        state, why = "skipped", str(e)
    except Exception as e:
        state, why = "failed", redact(str(e))
        case.say(traceback.format_exc())
        try:
            case.say(case.diagnostics())
        except Exception as more:
            case.say("diagnostics:", more)
    finally:
        case.cleanup()
    with open(os.path.join(args.logs, name + ".log"), "w") as f:
        f.write("\n".join(case.output + [f"{state} {why}"]) + "\n")
    seconds = int(time.monotonic() - started)
    print(f"{state.upper()} {name} ({seconds}s) {why}".rstrip(), flush=True)
    for line in case.output:
        if line.startswith("cleanup:") or state == "passed":
            print("  " + line[:1000], flush=True)
    return name, state, why, seconds


def summary(results):
    rows = ["| Case | Result | Seconds | Why |", "|---|---|---|---|"]
    for name, state, why, seconds in results:
        rows.append(f"| {name} | {state} | {seconds} | {why[:300].replace(chr(10), ' ').replace('|', '/')} |")
    count = {s: sum(r[1] == s for r in results) for s in ("passed", "failed", "skipped")}
    return "\n".join(rows) + "\n\n" + ", ".join(f"{n} {s}" for s, n in count.items())


def main(argv=None):
    args = parse(sys.argv[1:] if argv is None else argv)
    names = args.cases or list(CASES)
    run_id = secrets.token_hex(3)
    built = None
    try:
        engine = open_engine(args.docker_context, args.podman_socket)
        engine.run("version")
        args.paired = None
        if args.paired_podman_socket:
            if engine.kind != "podman":
                raise Refused("--paired-podman-socket goes with --podman-socket")
            args.paired = open_engine(podman_socket=args.paired_podman_socket)
            if args.paired.host_socket == engine.host_socket:
                raise Refused("--paired-podman-socket must name another engine")
            args.paired.run("version")
        args.logs = args.logs or tempfile.mkdtemp(prefix="brine-e2e-logs-")
        os.makedirs(args.logs, exist_ok=True)
        args.dill_pkl = args.dill_pkl or dill_pkl()
        if "upgrade" in names:
            previous_release(args)
        engine.pull(BUSYBOX)
        claimed = [(e, markers(e)) for e in (engine, args.paired) if e]
        if not args.image:
            built = f"localhost/brine-e2e-{run_id}:new"
            print("building " + built, flush=True)
            engine.run("build", "-t", built, ROOT, timeout=1500)
            args.image = built
    except Exception as e:
        print(f"not run: {redact(str(e))}", file=sys.stderr)
        return 2
    print(f"run {run_id}: {', '.join(names)}; logs in {args.logs}", flush=True)
    try:
        with tempfile.TemporaryDirectory() as work, concurrent.futures.ThreadPoolExecutor(max(1, args.jobs)) as pool:
            args.work = work
            order = list(CASES)
            futures = [pool.submit(run_case, n, engine, run_id, order.index(n), args) for n in names]
            results = [f.result() for f in futures]
    finally:
        # Brine's agent claims its engine with a volume that all cases share, and
        # that would stop any later dill there.
        for e, before in claimed:
            for name in markers(e) - before:
                e.run("volume", "rm", name, check=False)
        if built:
            engine.run("rmi", built, check=False)
    table = summary(results)
    print("\n" + table)
    with open(os.path.join(args.logs, "summary.md"), "w") as f:
        f.write(table + "\n")
    return 1 if any(r[1] == "failed" for r in results) else 0


if __name__ == "__main__":
    sys.exit(main())
