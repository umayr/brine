"""The harness's own logic, with fake engines. No engine is touched.

    python3 -m unittest discover -s tests/e2e
"""

import os
import shutil
import subprocess
import tempfile
import types
import unittest
from unittest import mock

import cases
import harness
import run


class Runner:
    """records the commands; answers from a table of (words, code, output)"""

    def __init__(self, *answers):
        self.calls, self.answers = [], answers

    def __call__(self, argv, **kw):
        self.calls.append((argv, kw))
        for words, code, out in self.answers:
            if words in " ".join(argv):
                return types.SimpleNamespace(returncode=code, stdout=out, stderr="")
        return types.SimpleNamespace(returncode=0, stdout="", stderr="")

    def lines(self):
        return [" ".join(argv) for argv, _ in self.calls]


class OpenEngine(unittest.TestCase):
    def test_refusals(self):
        runner = Runner()
        for kw in [{}, {"docker_context": "a", "podman_socket": "/run/p.sock"}, {"docker_context": "orbstack"},
                   {"docker_context": "default"}, {"docker_context": "OrbStack"}, {"podman_socket": "relative.sock"},
                   {"podman_socket": "unix:///var/run/docker.sock"}, {"podman_socket": "/Users/x/.orbstack/run/a.sock"}]:
            with self.assertRaises(harness.Refused, msg=str(kw)):
                harness.open_engine(runner=runner, **kw)
        self.assertEqual(runner.calls, [], "a refused name is never tried")

    def test_context_pointing_at_orbstack(self):
        runner = Runner(("context inspect", 0, "unix:///Users/x/.orbstack/run/docker.sock\n"))
        with self.assertRaises(harness.Refused):
            harness.open_engine(docker_context="renamed", runner=runner)

    def test_unknown_context(self):
        with self.assertRaises(harness.Refused):
            harness.open_engine(docker_context="nope", runner=Runner(("context inspect", 1, "")))

    def test_every_command_names_the_engine(self):
        runner = Runner()
        with mock.patch.dict(os.environ, {"DOCKER_HOST": "unix:///elsewhere"}):
            harness.open_engine(docker_context="ci", runner=runner).run("ps")
            harness.open_engine(podman_socket="unix:///run/podman/podman.sock", runner=runner).run("ps")
        self.assertEqual(runner.lines()[1:], ["docker --context ci ps", "podman --url unix:///run/podman/podman.sock ps"])
        self.assertNotIn("DOCKER_HOST", runner.calls[1][1]["env"])
        # One that reads the terminal would suspend the whole run.
        self.assertEqual({kw.get("stdin") for _, kw in runner.calls}, {subprocess.DEVNULL})

    def test_nothing_runs_without_an_engine(self):
        with mock.patch("sys.stderr"):
            self.assertEqual(run.main([]), 2)
            self.assertEqual(run.main(["--docker-context", "default"]), 2)


class Answers(unittest.TestCase):
    def test_only_a_plain_success_counts(self):
        ok = harness.operation(200, "pulling\n[brine:done] request " + "a" * 32)
        self.assertEqual((ok["outcome"], ok["request"]), ("success", "a" * 32))
        for status, body in [(200, ""), (200, "working"), (200, "[brine:done]\n[brine:error] no"), (0, "refused"),
                             (202, '{"status":"unknown"}'), (409, '{"error":"no"}'), (500, "[brine:done]"),
                             (409, '{"outcome":"success"}')]:
            self.assertNotEqual(harness.operation(status, body)["outcome"], "success", (status, body))

    def test_only_a_sent_and_succeeded_apply_counts(self):
        done = ("Created container a\n", "sent", "done Deployed 0a1b2c3d this machine")
        self.assertEqual(harness.applied(200, *done)["outcome"], "success")
        for status, body, sent, record in [(409, "Not done. Nothing was sent.", "not-sent", ""), (200, done[0], None, done[2]),
                                           (409, *done), (200, done[0], "sent", "wrong Declined 0a1b2c3d"),
                                           (200, done[0], "sent", "wrong Deploy failed 0a1b2c3d container a done"),
                                           (200, "done", "sent", ""), (200, "", "sent", "unknown Deployed"), (0, "refused", None, "")]:
            self.assertNotEqual(harness.applied(status, body, sent, record)["outcome"], "success", (status, body, sent, record))

    def test_a_reviewed_apply_that_is_declined_fails_the_case(self):
        declined = (200, "", {"X-Brine-Host-Apply": "sent"})
        review = (200, '<input name="request" value="r1">', {})
        record = ('<section data-host-record="r1" data-level="wrong" data-words="Declined" data-result="declined">'
                  '<b>Declined</b> <p>engine_unavailable</p></section>')
        brine = types.SimpleNamespace(post=mock.Mock(side_effect=[review, declined]), get=mock.Mock(return_value=record))
        with self.assertRaises(harness.Failure) as raised:
            harness.Stack(None, brine, "s", None).reviewed(restore="app:1")
        self.assertIn("engine_unavailable", str(raised.exception))

    def test_an_apply_to_a_host_that_is_not_ready_is_sent_again(self):
        not_ready = (409, harness.NOT_READY + ". Nothing was sent; try again.", {"X-Brine-Host-Apply": "not-sent"})
        done = (200, "", {"X-Brine-Host-Apply": "sent"})
        unconfirmed = (409, "Not done. Type the stack's name. Nothing was sent.", {"X-Brine-Host-Apply": "not-sent"})
        plan = {"request": "r1", "text": ""}
        # Asked again while the host has not answered and while it runs.
        records = [f'<section data-host-record="r1" data-level="{level}" data-words="x"{result}>'
                   for level, result in (("unknown", ""), ("running", ' data-result="running"'),
                                         ("done", ' data-result="succeeded"'))]
        brine = types.SimpleNamespace(post=mock.Mock(side_effect=[not_ready, done]), get=mock.Mock(side_effect=records))
        with mock.patch("time.sleep"):
            answer = harness.Stack(None, brine, "s", None).apply(plan)
        self.assertEqual((answer["outcome"], brine.post.call_count, brine.get.call_count), ("success", 2, 3))
        # Any other refusal is the answer: it is not asked twice.
        brine = types.SimpleNamespace(post=mock.Mock(side_effect=[unconfirmed, done]))
        answer = harness.Stack(None, brine, "s", None).apply(plan)
        self.assertEqual((answer["outcome"], brine.post.call_count), ("not-success", 1))

    def test_a_host_that_is_not_ready_is_asked_again(self):
        not_ready = (503, '{"error":"up was refused (host_not_ready: try again). No operation was started."}')
        brine = types.SimpleNamespace(api=mock.Mock(side_effect=[not_ready, (200, "[brine:done]")]))
        with mock.patch("time.sleep"):
            answer = harness.Stack(None, brine, "s", None).op()
        self.assertEqual((answer["outcome"], brine.api.call_count), ("success", 2))

    def test_a_snapshot_list_from_a_host_that_is_not_ready_is_asked_again(self):
        not_ready = (503, '{"error":"the snapshots are unavailable (host_not_ready: try again)."}')
        brine = types.SimpleNamespace(api=mock.Mock(side_effect=[not_ready, (200, '[{"id":"a"}]')]))
        with mock.patch("time.sleep"):
            self.assertEqual(harness.Stack(None, brine, "s", None).snapshots(), [{"id": "a"}])
        brine = types.SimpleNamespace(api=mock.Mock(side_effect=[(503, '{"error":"no"}')]))
        with self.assertRaises(harness.Failure):
            harness.Stack(None, brine, "s", None).snapshots()

    def test_a_failed_command_has_no_answer(self):
        engine = harness.Engine("docker", ["docker"], "", Runner(("inspect", 1, "Error: no such object")))
        self.assertEqual(engine.run("inspect", "x", check=False), "")
        with self.assertRaises(harness.Failure):
            engine.run("inspect", "x")

    def test_reading_no_files_is_not_unchanged_data(self):
        engine = harness.Engine("docker", ["docker"], "", Runner(("volume inspect", 0, "[{}]")))
        with self.assertRaises(harness.Failure):
            harness.Stack(None, None, "s", engine).checksums()

    def test_missing_volume_is_not_created_by_looking(self):
        runner = Runner(("volume inspect", 1, ""))
        with self.assertRaises(harness.Failure):
            harness.Stack(None, None, "s", harness.Engine("docker", ["docker"], "", runner)).value()
        self.assertNotIn(" run ", " ".join(runner.lines()))


class Secrets(unittest.TestCase):
    def test_redacted(self):
        token = harness.secret("e2e-0123456789abcdef")
        text = harness.redact(f"t={token} BRINE_JOIN=abc.def Authorization: Bearer xyz --join zzz")
        for word in (token, "abc.def", "xyz", "zzz"):
            self.assertNotIn(word, text)

    def test_tokens_are_not_on_the_command_line(self):
        runner = Runner()
        case = new_case(harness.Engine("docker", ["docker", "--context", "ci"], "/var/run/docker.sock", runner))
        brine = harness.Brine(case, "img")
        with mock.patch.object(brine, "healthy"):
            brine.start()
        line = runner.lines()[-1]
        self.assertNotIn(brine.token, line)
        self.assertNotIn(brine.password, line)
        self.assertEqual(runner.calls[-1][1]["env"]["BRINE_API_TOKEN"], brine.token)


def new_case(engine, name="one"):
    return harness.Case(name, engine, "abc123", 42010, types.SimpleNamespace())


class Cleanup(unittest.TestCase):
    def test_removes_only_what_it_made_by_name(self):
        kept = harness.hashlib.sha256(b"e2eabc123-one-app").hexdigest()[:16]
        runner = Runner(("ps -aq --filter label=dill.stack=", 0, "cid1"),
                        ("network ls", 0, "bridge\ne2eabc123-one-app\ne2eabc123-one-app-other\nother_default"),
                        ("images --format", 0, f"nginx:latest\nlocalhost/dill-kept/{kept}/x:1\nlocalhost/dill-kept/ffff/x:1"),
                        ("image inspect", 0, "sha256:1234"))
        engine = harness.Engine("docker", ["docker"], "", runner)
        case = new_case(engine)
        brine = harness.Brine(case, "img")
        with mock.patch.object(brine, "healthy"):
            brine.start()
        case.stack(brine).build(1)
        del runner.calls[:]
        case.cleanup()
        removals = [line[len("docker "):] for line in runner.lines() if " rm" in line or " rmi" in line]
        self.assertEqual(removals[0], "rm -f -v brine-e2e-abc123-one-brine", "Brine goes first")
        for line in removals:
            self.assertRegex(line, r"(abc123|cid1$|rmi -f 1234$|" + kept + ")")
            self.assertNotIn("prune", line)
        self.assertIn("volume rm e2eabc123-one-app_data", removals)
        self.assertIn("network rm e2eabc123-one-app", removals)
        self.assertNotIn("network rm e2eabc123-one-app-other", removals)

    def test_a_removal_that_fails_is_said(self):
        engine = harness.Engine("docker", ["docker"], "", Runner(("volume rm", 1, "volume is in use")))
        case = new_case(engine)
        case.note("volume", "v")
        case.cleanup()
        self.assertIn("in use", " ".join(case.output))


class Features(unittest.TestCase):
    def test_each_has_a_job_on_each_engine(self):
        with open(os.path.join(run.ROOT, ".github", "workflows", "e2e.yml")) as f:
            self.assertEqual(f.read().count(f"feature: [{', '.join(cases.FEATURES)}]"), 2)

    def test_one_stands_for_its_cases(self):
        self.assertEqual(run.parse(["data", "git"]).cases, [*cases.FEATURES["data"], "git"])


class Running(unittest.TestCase):
    def results(self, *functions):
        table = {f"c{i}": f for i, f in enumerate(functions)}
        with tempfile.TemporaryDirectory() as logs, mock.patch.dict(run.CASES, table, clear=True), mock.patch("builtins.print"):
            args = types.SimpleNamespace(port_base=42000, logs=logs)
            engine = harness.Engine("docker", ["docker"], "", Runner())
            return [run.run_case(n, engine, "abc", i, args) for i, n in enumerate(table)]

    def test_skipped_and_failed_are_never_passed(self):
        def skips(case):
            raise harness.Skip("no second engine")

        def fails(case):
            harness.ensure(False, "data differs")

        def crashes(case):
            raise KeyError("x")
        results = self.results(skips, fails, crashes, lambda case: None)
        self.assertEqual([r[1] for r in results], ["skipped", "failed", "failed", "passed"])
        self.assertIn("1 passed, 2 failed, 1 skipped", run.summary(results))

    def test_podman_without_a_second_engine_skips_the_paired_agent(self):
        runner = Runner()
        case = new_case(harness.Engine("podman", ["podman"], "/run/p.sock", runner))
        case.options.paired, case.options.image = None, "img"
        with self.assertRaisesRegex(harness.Skip, "second Podman engine"):
            cases.paired(case)
        self.assertEqual(runner.calls, [])

    def test_podman_agent_runs_on_the_second_engine(self):
        first, second = Runner(), Runner(("image inspect", 0, "sha256:1"))
        case = new_case(harness.Engine("podman", ["podman", "--url", "a"], "/run/a/p.sock", first))
        case.options.paired = harness.Engine("podman", ["podman", "--url", "b"], "/run/b/p.sock", second)
        harness.Paired(case, harness.Brine(case, "img", agents=True)).run_agent("img", "secret-join")
        self.assertEqual(first.calls, [])
        line = second.lines()[-1]
        self.assertIn("--network host", line)
        self.assertIn("-v /run/b:/run/b", line)
        self.assertIn("--engine-socket /run/b/p.sock", line)
        self.assertNotIn("secret-join", line)

    def test_upgrade_without_a_release_is_skipped(self):
        case = new_case(harness.Engine("docker", ["docker"], "", Runner()))
        case.options.previous_image = None
        with self.assertRaises(harness.Skip):
            cases.upgrade(case)

    def test_releases(self):
        self.assertEqual(run.releases("verify-x v0.19.0-rc1 v0.18.0 v0.9.0"), ["v0.18.0", "v0.9.0"])

    def test_a_tag_without_an_image_was_not_released(self):
        def previous(error):
            args, engine = mock.Mock(previous_image=None), mock.Mock()
            engine.pull.side_effect = [harness.Failure(error), None]
            with mock.patch.object(run, "output", return_value="v0.2.0 v0.1.0"):
                run.previous_release(args, engine)
            return args.previous_image

        for error in ("manifest unknown", f"{run.RELEASE_IMAGE}:v0.2.0: not found"):
            self.assertEqual(previous("pull: " + error), f"{run.RELEASE_IMAGE}:v0.1.0")
        with self.assertRaises(harness.Failure):
            previous("pull: toomanyrequests")

    def test_a_release_is_not_upgraded_from_itself(self):
        args = mock.Mock(previous_image=None)
        with tempfile.TemporaryDirectory() as root, mock.patch.object(run, "ROOT", root):
            for argv in (["init", "-q"], ["commit", "-q", "--allow-empty", "-m", "one"], ["tag", "v0.1.0"],
                         ["commit", "-q", "--allow-empty", "-m", "two"], ["tag", "v0.2.0"]):
                run.output("git", "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false",
                           "-c", "tag.gpgsign=false", *argv)
            run.previous_release(args, mock.Mock())
        self.assertEqual(args.previous_image, f"{run.RELEASE_IMAGE}:v0.1.0")


class Restarting(unittest.TestCase):
    def brine(self, *answers, kind="podman"):
        runner = Runner(*answers)
        brine = harness.Brine(new_case(harness.Engine(kind, [kind], "/run/x.sock", runner)), "brine:test")
        return brine, runner

    def test_a_killed_brine_is_cleaned_up_before_it_can_be_started(self):
        brine, runner = self.brine()
        netns = iter(["/run/netns/old", "/run/netns/old", ""])
        with mock.patch.object(brine.engine, "run", side_effect=lambda *a: next(netns) if a[0] == "inspect" else ""):
            brine.kill()
        self.assertEqual(list(netns), [], "it asked until the network was gone")
        brine, runner = self.brine(kind="docker")
        brine.kill()
        self.assertEqual(len(runner.calls), 1)

    def test_a_dead_port_is_told_from_a_dead_brine(self):
        for code, says in [(0, "port forwarding is broken"), (1, "gave up")]:
            brine, _ = self.brine(("healthcheck", code, ""))
            with mock.patch.object(harness, "wait_for", side_effect=harness.Failure("gave up")):
                with self.assertRaisesRegex(harness.Failure, says):
                    brine.healthy()


class Recipes(unittest.TestCase):
    def test_the_remove_case_runs_the_guides_commands(self):
        with open(os.path.join(run.ROOT, "docs", "snapshots.md")) as f:
            guide = f.read()
        self.assertIn(f'"{cases.GUIDE_SAVE}"', guide)
        self.assertIn(f'"{cases.GUIDE_REMOVE}"', guide)

    def test_the_guides_remove_command_deletes_one_snapshot_only(self):
        for snapshot, left, done in (("aa", {"ab", "b", ""}, True), ("gone", {"aa", "ab", "b", ""}, True),
                                     ("", {"aa", "ab", "b", ""}, False), ("a*", {"aa", "ab", "b", ""}, True),
                                     ("aa b", {"aa", "ab", "b", ""}, True)):
            with self.subTest(snapshot=snapshot), tempfile.TemporaryDirectory() as tmp:
                for name in ("aa", "ab", "b", ""):
                    for end in (".tar", ".tar.sha256"):
                        open(os.path.join(tmp, name + end), "w").close()
                command = cases.GUIDE_REMOVE.replace('\\"', '"').replace("/backups", tmp)
                ran = subprocess.run(["sh", "-c", command], env={"PATH": os.environ["PATH"], "DILL_SNAPSHOT_ID": snapshot},
                                     capture_output=True)
                self.assertEqual({n.removesuffix(".sha256").removesuffix(".tar") for n in os.listdir(tmp)}, left)
                self.assertEqual(ran.returncode == 0, done, ran.stderr)
        # Without its folder nothing says that the copy is gone.
        command = cases.GUIDE_REMOVE.replace('\\"', '"').replace("/backups", "/nonexistent-backups")
        self.assertNotEqual(subprocess.run(["sh", "-c", command], env={"PATH": os.environ["PATH"], "DILL_SNAPSHOT_ID": "aa"},
                                           capture_output=True).returncode, 0)

    @unittest.skipUnless(shutil.which("pkl") and shutil.which("go"), "pkl and go are needed to evaluate recipes")
    def test_recipes_evaluate_against_dill(self):
        health = ("test ! -f /tmp/bad", "interval = 1.s retries = 2")
        jobs = 'jobs { ["j"] { image = "x"; trigger = "manual"; command { "true" } mounts { ' + harness.mount("data") + " } } }"
        with tempfile.TemporaryDirectory() as tmp:
            shutil.copy(run.dill_pkl(), os.path.join(tmp, "dill.pkl"))
            for i, text in enumerate([harness.recipe("a", "docker", "x"),
                                      harness.recipe("a", "podman", "x", snapshot=True, health=health, jobs=jobs, pull="missing"),
                                      harness.recipe("a", "docker", "x", snapshot=cases.guide_snapshot()),
                                      harness.recipe("a", "docker", "x", snapshot=cases.guide_snapshot(remove=True))]):
                path = os.path.join(tmp, f"{i}.pkl")
                with open(path, "w") as f:
                    f.write(text)
                p = subprocess.run(["pkl", "eval", path], capture_output=True, text=True, timeout=120)
                self.assertEqual(p.returncode, 0, p.stderr)


if __name__ == "__main__":
    unittest.main()
