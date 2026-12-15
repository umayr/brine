#!/usr/bin/env python3
"""Exercise the combined binary's prepared HTTPS path on hosted native Docker."""

import base64
import hashlib
import http.client
import json
import os
from pathlib import Path
import re
import secrets
import socket
import ssl
import subprocess
import sys
import tempfile
import time
import uuid


JOURNAL = "X-Dill-Journal-Id"
SOCKET = "/var/run/docker.sock"
IDS = re.compile(r"[0-9a-f]{64}\Z")


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def main():
    require(sys.platform == "linux" and os.environ.get("RUNNER_ENVIRONMENT") == "github-hosted"
            and os.environ.get("DILL_TEST_PREPARED_HTTPS") == "1", "requires disposable hosted Linux")
    daemon = os.environ["DILL_ALPHA_EXPECTED_DAEMON_ID"]
    require(re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9:-]{7,127}", daemon), "invalid enrolled Docker identity")
    dill, pkl = (str(Path(p).resolve(strict=True)) for p in sys.argv[1:])
    schema = Path(__file__).resolve().parent.parent.joinpath("dill.pkl").read_bytes()
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix="dill-prepared-https-", dir=os.environ["RUNNER_TEMP"]) as work:
        root = Path(work)
        stage, catalog, coordination, history, candidates, auth, docker_cfg, missing = [
            root / name for name in ("stage", "catalog", "coordination", "history", "candidates", "auth", "docker", "missing")
        ]
        for child in (stage, catalog, coordination, history, candidates, auth, docker_cfg, missing):
            child.mkdir(mode=0o700)
        clean_env = {"PATH": "/usr/bin:/bin", "HOME": work}

        def docker(*args):
            done = subprocess.run(["/usr/bin/docker", "--config", str(docker_cfg), "--host", "unix://" + SOCKET, *args],
                                  env=clean_env, timeout=90, check=False, capture_output=True, text=True)
            require(done.returncode == 0, f"Docker fixture command failed: {args[0]} {args[1]}")
            return done.stdout.strip()

        require(docker("info", "--format", "{{.ID}}") == daemon, "Docker identity differs from pre-checkout enrollment")
        stack = "dillhttps" + secrets.token_hex(8)
        name = stack + "_web"
        # A second stack whose health check always fails: the engine reports it
        # unhealthy within about a second, so its apply fails fast (failed/partial).
        fail_stack = stack + "x"
        # Stacks reading Pkl env values through an operator env file (and one
        # whose variable the file does not define).
        env_stack, missing_stack = stack + "v", stack + "m"
        env_file = auth / "stack.env"
        env_values = ["dill-qual-" + secrets.token_hex(12) for _ in range(3)]
        env_extra = '; environment { ["APP_TOKEN"] = read("env:QUAL_TOKEN") }'
        env_file.write_text(f"QUAL_TOKEN={env_values[0]}\n", encoding="ascii")
        agent = None
        monitor_dir = root / "monitor"
        subprocess.run([dill, "agent", "init-https", "--dir", str(monitor_dir)], env=clean_env,
                       stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, check=True, timeout=10)
        deploy_file = auth / "deploy-token"
        deploy_file.write_text(secrets.token_urlsafe(32) + "\n", encoding="ascii")
        deploy = deploy_file.read_text().strip()
        monitor = (monitor_dir / "token").read_text().strip()
        cert_path = monitor_dir / "tls-cert.pem"
        expected_cert = ssl.PEM_cert_to_DER_cert(cert_path.read_text())
        tls = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
        # The fixture's generated certificate has no DNS name; use only this
        # exact trust anchor plus an explicit leaf check before sending tokens.
        tls.check_hostname = False
        tls.load_verify_locations(cafile=str(cert_path))
        with socket.socket() as listener:
            listener.bind(("127.0.0.1", 0))
            port = listener.getsockname()[1]
        base = [dill, "agent", "--https-listen", f"127.0.0.1:{port}", "--https-dir", str(monitor_dir),
                "--https-deploy-token-file", str(deploy_file), "--engine-socket", SOCKET, "--daemon-id", daemon,
                "--engine-id", str(uuid.uuid4()), "--generation", "1", "--https-staging-root", str(stage),
                "--https-staging-catalog", str(catalog), "--https-preview-state", str(coordination), "--https-preview-pkl", pkl,
                "--https-stack-env-file", f"{env_stack}={env_file}"]
        ordinary = ["stage", "manifest", "preview", "journal", "status", "journal-apply"]
        prepared = ["stage", "manifest", "preview", "journal", "status", "candidate-prepare", "candidate-apply"]

        def command(is_prepared, journal_dir):
            args = base + ["--https-apply-state", str(journal_dir)]
            if is_prepared:
                args += ["--https-prepared-store", str(candidates)]
            for grant in prepared if is_prepared else ordinary:
                args += ["--https-deploy-grant", grant]
            return args

        def request(method, path, token, data=None, journal=None, discard=False):
            conn = http.client.HTTPSConnection("127.0.0.1", port, context=tls, timeout=45)
            try:
                conn.connect()
                require(conn.sock.getpeercert(binary_form=True) == expected_cert, "unexpected loopback TLS leaf")
                # The server permits 30s of verification plus five minutes of
                # admitted work. Keep the short timeout for every other call.
                if method == "POST" and path in ("/v1/deploy/journal-apply", "/v1/deploy/candidate-apply"):
                    conn.sock.settimeout(365)
                headers = {"Authorization": "Bearer " + token}
                if journal is not None:
                    headers[JOURNAL] = journal
                body = None
                if data is not None:
                    headers["Content-Type"] = "application/json"
                    body = json.dumps(data, separators=(",", ":")).encode()
                conn.request(method, path, body=body, headers=headers)
                response = conn.getresponse()
                return response.status, response.headers, b"" if discard else response.read(2 << 20)
            finally:
                conn.close()

        def expect(method, path, token, code, data=None, journal=None, discard=False):
            status, headers, body = request(method, path, token, data, journal, discard)
            # Agent error bodies are fixed one-line messages without fixture values.
            require(status == code, f"{method} {path} gave {status}, expected {code}: " + (body[:120].decode("ascii", "replace").strip() if status >= 400 else ""))
            require(headers.get("Cache-Control") == "no-store", "agent response not no-store")
            return headers, json.loads(body) if body and code < 300 else None

        def start(is_prepared):
            nonlocal agent
            log = root / "agent.stderr"
            with log.open("wb") as stderr:
                agent = subprocess.Popen(command(is_prepared, history), env=clean_env, stdout=subprocess.DEVNULL, stderr=stderr)
            deadline = time.monotonic() + 15
            while time.monotonic() < deadline:
                if agent.poll() is not None:
                    # Launcher diagnostics are fixed and do not contain fixture tokens.
                    raise RuntimeError("agent startup failed: " + log.read_text()[:500])
                try:
                    _, caps = expect("GET", "/v1/capabilities", monitor, 200)
                    require(caps["deployment_grants"] == sorted(prepared if is_prepared else ordinary), "wrong configured grant set")
                    return
                except (ConnectionRefusedError, ConnectionResetError):
                    time.sleep(0.05)
            raise RuntimeError("loopback agent readiness timed out")

        def stop():
            nonlocal agent
            if agent is not None:
                if agent.poll() is None:
                    agent.terminate()
                    try:
                        agent.wait(timeout=5)
                    except subprocess.TimeoutExpired:
                        agent.kill()
                        agent.wait(timeout=5)
                agent = None

        def image(tag):
            # Prepared updates accept image-only services, so the fixture image's own
            # default command must keep running. Alpine's exits at once, which raced
            # the engine's State.Running readiness check and made the seed flake.
            docker("image", "pull", "docker.io/library/nginx:" + tag)
            digests = docker("image", "inspect", "--format", "{{range .RepoDigests}}{{println .}}{{end}}", "nginx:" + tag).splitlines()
            for d in digests:
                digest = d.split("@", 1)[-1]
                if re.fullmatch(r"sha256:[0-9a-f]{64}", digest):
                    ref = "docker.io/library/nginx@" + digest
                    return ref, docker("image", "inspect", "--format", "{{.Id}}", ref)
            raise RuntimeError("Fixture image did not resolve to a local digest")

        def upload(ref, name=None, extra=""):
            name = name or stack
            src = f'amends "dill.pkl"\nconfig {{ name = "{name}"; engine = "docker"; services {{ ["web"] {{ image = "{ref}"; pullPolicy = "never"{extra} }} }} }}\n'.encode()
            files = [{"path": path, "bytes": base64.b64encode(data).decode(), "length": len(data), "sha256": hashlib.sha256(data).hexdigest()}
                     for path, data in (("compose.pkl", src), ("dill.pkl", schema))]
            _, row = expect("POST", "/v1/snapshots", deploy, 201, {"schema": "dill.snapshot.v1", "entrypoint": "compose.pkl", "files": files})
            _, detail = expect("GET", "/v1/snapshots/" + row["stage_id"], deploy, 200)
            return {"stack": name, "stageId": row["stage_id"], "manifestSha256": detail["manifest_sha256"]}

        def env_container():
            out = docker("container", "inspect", "--format", "{{.Id}}\n{{range .Config.Env}}{{println .}}{{end}}", env_stack + "_web").splitlines()
            require(out and IDS.fullmatch(out[0]), "missing env fixture container")
            return out[0], [l for l in out[1:] if l.startswith("APP_TOKEN=")]

        def raw(path, data, code, journal=None):
            status, headers, body = request("POST", path, deploy, data, journal)
            # Agent error bodies are fixed one-line messages without fixture values.
            require(status == code, f"{path} gave {status}, expected {code}: " + (body[:120].decode("ascii", "replace").strip() if status >= 400 else ""))
            for v in env_values:
                require(v.encode() not in body and v.encode() not in json.dumps(dict(headers)).encode(), "environment value left the host")
            return headers, body

        def container():
            got = docker("container", "inspect", "--format", "{{.Id}} {{.Image}}", name).split()
            require(len(got) == 2 and IDS.fullmatch(got[0]), "missing exact fixture container")
            return got

        try:
            old_ref, old_image = image("1.28-alpine")
            new_ref, new_image = image("1.29-alpine")
            require(old_ref != new_ref and old_image != new_image, "fixture must replace actual image content")
            start(False)
            _, value = expect("GET", "/v1/deploy/journal", deploy, 200)
            journal = value["journalId"]
            old_src = upload(old_ref)
            headers, view = expect("POST", "/v1/deploy/preview", deploy, 200, old_src, journal)
            require(headers.get("X-Dill-Deployment-Mode") == "create", "seed did not qualify as create")
            before = secrets.token_hex(16)
            print("prepared HTTPS phase: ordinary managed seed", flush=True)
            try:
                _, seed = expect("POST", "/v1/deploy/journal-apply", deploy, 200,
                                 old_src | {"selectionDigest": view["selectionDigest"], "requestId": before, "confirm": "create"}, journal)
            except TimeoutError:
                # Observe only the original request. A timeout is not a signal
                # to seed a second time or continue from guessed ownership.
                try:
                    status, _, body = request("GET", "/v1/deploy/operations/" + before, deploy, journal=journal)
                    state = json.loads(body).get("state") if status == 200 else "unavailable"
                    print(f"original seed after timeout: HTTP {status}, state {state}", flush=True)
                except (OSError, ValueError, http.client.HTTPException):
                    print("original seed after timeout: status unavailable", flush=True)
                raise
            if seed.get("requestId") != before or seed.get("state") != "succeeded":
                # Only enumerated outcome fields: no tokens, paths or fixture values. A failed
                # status now carries Dill's error codes, which say why.
                codes = [e.get("code") for e in seed.get("errors") or [] if isinstance(e, dict)]
                print(f"seed outcome: state={seed.get('state')} effects={seed.get('effects')} "
                      f"sameRequest={seed.get('requestId') == before} errors={codes}", flush=True)
                # Enumerated engine state only: an exited fixture is a fixture bug, not an agent failure.
                print("seed container state: " + docker("container", "ls", "--all", "--filter", "label=dill.stack=" + stack,
                                                       "--format", "{{.Status}}"), flush=True)
            require(seed["requestId"] == before and seed["state"] == "succeeded", "seed did not establish managed ownership")
            old_id, seen_old_image = container()
            require(seen_old_image == old_image, "wrong managed seed image")
            net_id = docker("network", "inspect", "--format", "{{.Id}}", stack)
            print("prepared HTTPS phase: failed apply reports its reason", flush=True)
            fail_src = upload(old_ref, fail_stack, "; healthcheck { test = new ShellTest { script = \"exit 1\" }; interval = 1.s; timeout = 1.s; retries = 1 }")
            _, fail_view = expect("POST", "/v1/deploy/preview", deploy, 200, fail_src, journal)
            failed_id = secrets.token_hex(16)
            _, failed = expect("POST", "/v1/deploy/journal-apply", deploy, 200,
                               fail_src | {"selectionDigest": fail_view["selectionDigest"], "requestId": failed_id, "confirm": "create"}, journal)
            # Only enumerated codes are printed, never fixture values.
            fail_codes = [e.get("code") for e in failed.get("errors") or [] if isinstance(e, dict)]
            print(f"failed apply: state={failed.get('state')} effects={failed.get('effects')} errors={fail_codes}", flush=True)
            require(failed["requestId"] == failed_id and failed["state"] == "failed" and failed["effects"] in ("none", "partial"),
                    "unhealthy fixture did not fail the apply")
            require(failed.get("errors") and all(isinstance(e, dict) and set(e) == {"code", "message"} and re.fullmatch(r"[A-Z][A-Z0-9_]{0,63}", e["code"])
                                                 and isinstance(e["message"], str) and len(e["message"]) <= 200 for e in failed["errors"]),
                    "failed apply carried no valid error codes")
            _, looked_up = expect("GET", "/v1/deploy/operations/" + failed_id, deploy, 200, journal=journal)
            require(looked_up == failed, "status lookup lost the failure reason")
            print("prepared HTTPS phase: operator env file", flush=True)

            def env_apply(src, view, confirm):
                rid = secrets.token_hex(16)
                _, body = raw("/v1/deploy/journal-apply", src | {"selectionDigest": view["selectionDigest"], "requestId": rid, "confirm": confirm}, 200, journal)
                return json.loads(body)

            def env_preview(src, mode):
                headers, body = raw("/v1/deploy/preview", src, 200, journal)
                require(headers.get("X-Dill-Deployment-Mode") == mode, "unexpected deployment mode")
                return json.loads(body)

            def env_action(view):
                return {r["name"]: r["action"] for r in view["resources"] if r["kind"] == "container"}[env_stack + "_web"]

            env_src = upload(old_ref, env_stack, env_extra)
            view = env_preview(env_src, "create")
            require(env_apply(env_src, view, "create")["state"] == "succeeded", "env stack create failed")
            env_id, env_seen = env_container()
            require(env_seen == ["APP_TOKEN=" + env_values[0]], "container did not receive the env file value")
            # Unchanged value: nothing to recreate.
            view = env_preview(env_src, "update")
            require(env_action(view) == "ensure-started", "unchanged env value planned a recreate")
            # Rotation: a changed value plans and performs a recreate.
            env_file.write_text(f"QUAL_TOKEN={env_values[1]}\n", encoding="ascii")
            stale = env_preview(env_src, "update")
            require(env_action(stale) == "recreate" and stale["selectionDigest"] != view["selectionDigest"], "rotated env value did not change the plan")
            # The file changing after the preview invalidates the reviewed digest.
            env_file.write_text(f"QUAL_TOKEN={env_values[2]}\n", encoding="ascii")
            raw("/v1/deploy/journal-apply", env_src | {"selectionDigest": stale["selectionDigest"], "requestId": secrets.token_hex(16), "confirm": "update"}, 409, journal)
            require(env_container() == (env_id, ["APP_TOKEN=" + env_values[0]]), "refused apply changed the container")
            fresh = env_preview(env_src, "update")
            require(env_apply(env_src, fresh, "update")["state"] == "succeeded", "rotation apply failed")
            new_env_id, env_seen = env_container()
            require(new_env_id != env_id and env_seen == ["APP_TOKEN=" + env_values[2]], "rotation did not recreate the container with the new value")
            # An unusable file (group-readable) fails before the engine is touched, with a fixed message.
            env_file.chmod(0o640)
            status, _, body = request("POST", "/v1/deploy/preview", deploy, env_src, journal)
            require(status == 409 and body.strip() == b"operator environment file unavailable", "unusable env file was not refused with the fixed message")
            env_file.chmod(0o600)
            # A variable the file does not define fails evaluation and creates nothing.
            missing_src = upload(old_ref, missing_stack, '; environment { ["APP_TOKEN"] = read("env:QUAL_NOT_DEFINED") }')
            raw("/v1/deploy/preview", missing_src, 409, journal)
            require(not docker("container", "ls", "--all", "--quiet", "--filter", "label=dill.stack=" + missing_stack), "missing variable created resources")
            stop()
            start(True)
            print("prepared HTTPS phase: capture and reviewed apply", flush=True)
            new_src = upload(new_ref)
            headers, view = expect("POST", "/v1/deploy/preview", deploy, 200, new_src, journal)
            require(headers.get("X-Dill-Prior-Request") == before, "preview did not retain the journal predecessor")
            prep = new_src | {"selectionDigest": view["selectionDigest"], "priorRequestId": before}
            expect("POST", "/v1/deploy/candidates", monitor, 403, prep, journal)
            expect("POST", "/v1/deploy/candidates", deploy, 409, prep)
            expect("POST", "/v1/deploy/candidates", deploy, 409, prep | {"selectionDigest": "sha256:" + "0" * 64}, journal)
            _, review = expect("POST", "/v1/deploy/candidates", deploy, 200, prep, journal)
            require(review["journalId"] == journal and review["priorRequestId"] == before
                    and review["actions"] == [{"service": "web", "action": "recreate", "image": new_ref}], "wrong prepared review")
            require(container() == [old_id, old_image], "prepare mutated managed container")
            request_id = secrets.token_hex(16)
            apply = {"candidateDigest": review["candidateDigest"], "confirm": "apply-reviewed-candidate", "requestId": request_id}
            expect("POST", "/v1/deploy/checked-apply", deploy, 403, apply, journal)
            expect("POST", "/v1/deploy/candidate-apply", monitor, 403, apply, journal)
            expect("POST", "/v1/deploy/candidate-apply", deploy, 400, apply | {"confirm": "update"}, journal)
            # Allow the header to arrive, then discard the execution report.
            # This is lost outcome observation, not a crash after engine effect.
            expect("POST", "/v1/deploy/candidate-apply", deploy, 200, apply, journal, discard=True)
            changed, seen_new_image = container()
            require(changed != old_id and seen_new_image == new_image, "prepared apply did not replace exact image")
            stop()
            denied = subprocess.run(command(True, missing), env=clean_env, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, timeout=10, check=False)
            require(denied.returncode != 0 and not list(missing.iterdir()), "missing journal was replaced or startup did not fail closed")
            start(True)
            path = "/v1/deploy/operations/" + request_id
            expect("GET", path, deploy, 409)
            _, status = expect("GET", path, deploy, 200, journal=journal)
            require(status["requestId"] == request_id and status["state"] == "succeeded" and status["effects"] == "complete", "exact terminal request was not recovered")
            expect("POST", "/v1/deploy/candidate-apply", deploy, 409, apply | {"requestId": secrets.token_hex(16)}, journal)
            _, again = expect("GET", "/v1/deploy/operations/" + failed_id, deploy, 200, journal=journal)
            require(again == failed, "failure reason was not recovered after restart")
            require(container() == [changed, new_image] and docker("network", "inspect", "--format", "{{.Id}}", stack) == net_id,
                    "restart, status or refused replay changed resource identity")
            print("prepared HTTPS: reviewed exact digest, replaced pinned image, recovered original request after restart, refused replay and missing journal")
        finally:
            stop()
            for owner in (stack, fail_stack, env_stack, missing_stack):
                for kind in ("container", "network"):
                    extra = ("--all",) if kind == "container" else ()
                    matches = docker(kind, "ls", *extra, "--quiet", "--no-trunc", "--filter", "label=dill.stack=" + owner)
                    for resource in matches.splitlines():
                        require(IDS.fullmatch(resource), "refusing ambiguous fixture cleanup identity")
                        docker(kind, "rm", *(('--force',) if kind == "container" else ()), resource)


if __name__ == "__main__":
    main()
